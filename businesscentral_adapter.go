package accounting

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/qbitsoftware/accounting-service/businesscentral"
	"github.com/shopspring/decimal"
)

const providerBusinessCentral = "businesscentral"

// Keys of Config.Extra for Business Central. Config.APIID is the Entra
// application (client) id and Config.APIKey its client secret.
const (
	BCExtraTenantID    = "tenant_id"
	BCExtraEnvironment = "environment" // default "Production"
	BCExtraCompany     = "company"     // name or id; optional when there is one
	// BCExtraTemplateCustomer is the number of an existing customer whose
	// posting groups every new customer copies. Without posting groups Business
	// Central refuses to post anything for the customer.
	BCExtraTemplateCustomer = "template_customer"
)

// businessCentralProvider implements Provider on Microsoft Dynamics 365
// Business Central.
//
// Identity: Invoice.ID is Business Central's own GUID, which a sales document
// keeps from draft to posted; Invoice.Number is the number its series gave it.
// The caller's number travels as the external document number, and is how a
// document already sent is recognised. Customer.ID, Item.ID, Account.ID and
// Bank.ID are the register NUMBERS ("C00130"), because the ledger and the
// journals know nothing else.
//
// Nothing posted can be deleted or changed over the API: an invoice is undone
// with a credit note, a receipt by a person in Business Central.
type businessCentralProvider struct {
	client   *businesscentral.Client
	template string

	mu        sync.Mutex
	groups    *businesscentral.CustomerCard // the template's posting groups
	items     map[string]bool               // lower(number) of unblocked items
	countries map[string]bool
}

var (
	_ Provider           = (*businessCentralProvider)(nil)
	_ ReceiptCreator     = (*businessCentralProvider)(nil)
	_ PrepaymentProvider = (*businessCentralProvider)(nil)
)

func newBusinessCentralProvider(cfg Config) *businessCentralProvider {
	return &businessCentralProvider{
		client: businesscentral.New(businesscentral.Config{
			TenantID:     cfg.Extra[BCExtraTenantID],
			ClientID:     cfg.APIID,
			ClientSecret: cfg.APIKey,
			Environment:  cfg.Extra[BCExtraEnvironment],
			Company:      cfg.Extra[BCExtraCompany],
			BaseURL:      cfg.Extra["base_url"],
			LoginURL:     cfg.Extra["login_url"],
			HTTPClient:   cfg.HTTPClient,
		}),
		template: strings.TrimSpace(cfg.Extra[BCExtraTemplateCustomer]),
	}
}

func (p *businessCentralProvider) wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	switch businesscentral.StatusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		err = fmt.Errorf("%w: %w", ErrAuthFailed, err)
	case http.StatusNotFound:
		err = fmt.Errorf("%w: %w", ErrNotFound, err)
	case http.StatusTooManyRequests:
		err = fmt.Errorf("%w: %w", ErrRateLimit, err)
	}
	return &ProviderError{Provider: providerBusinessCentral, Op: op, Err: err}
}

func (p *businessCentralProvider) unsupported(op, why string) error {
	return &ProviderError{Provider: providerBusinessCentral, Op: op, Err: fmt.Errorf("%w: %s", ErrUnsupportedOperation, why)}
}

// ErrUnsupportedOperation is a provider that is supported, asked for something
// its API cannot do.
var ErrUnsupportedOperation = errors.New("not supported by this accounting program")

// TestConnection checks everything a sync needs, not only the sign-in, and
// names all that is missing at once: the setup is done by the customer's own
// administrator, for whom one round trip per missing permission is the slow way.
func (p *businessCentralProvider) TestConnection(ctx context.Context) error {
	if _, err := p.client.ResolveCompany(ctx); err != nil {
		return p.wrap("TestConnection", err)
	}
	var missing []string
	for _, r := range []struct {
		service bool
		name    string
	}{
		{false, "customers"}, {false, "salesInvoices"}, {false, "salesCreditMemos"}, {false, "customerPaymentJournals"},
		{false, "items"}, {false, "accounts"}, {false, "bankAccounts"}, {false, "taxGroups"},
		{true, "workflowCustomers"}, {true, "workflowSalesDocuments"}, {true, "workflowGenJournalBatches"},
		{true, "workflowGenJournalLines"}, {true, "Cust_LedgerEntries"},
	} {
		err := p.client.Probe(ctx, r.service, r.name)
		switch businesscentral.StatusOf(err) {
		case 0:
			if err != nil {
				return p.wrap("TestConnection", err)
			}
		case http.StatusNotFound:
			if r.service {
				missing = append(missing, "web service "+r.name+" is not published")
			} else {
				missing = append(missing, r.name+" is not available")
			}
		case http.StatusUnauthorized, http.StatusForbidden:
			missing = append(missing, "no permission to read "+r.name)
		default:
			return p.wrap("TestConnection", err)
		}
	}
	if len(missing) > 0 {
		return &ProviderError{Provider: providerBusinessCentral, Op: "TestConnection", Err: fmt.Errorf("%w: %s", ErrInvalidInput, strings.Join(missing, "; "))}
	}
	if p.template != "" {
		if _, err := p.templateGroups(ctx); err != nil {
			return p.wrap("TestConnection", err)
		}
	}
	return nil
}

// --- Customers ---

func (p *businessCentralProvider) templateGroups(ctx context.Context) (*businesscentral.CustomerCard, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.groups != nil {
		return p.groups, nil
	}
	if p.template == "" {
		return nil, fmt.Errorf("%w: no template customer is set, so a new customer has no posting groups and cannot be invoiced", ErrInvalidInput)
	}
	card, err := p.client.CustomerCard(ctx, p.template)
	if err != nil {
		return nil, err
	}
	if card == nil {
		return nil, fmt.Errorf("%w: template customer %s does not exist", ErrInvalidInput, p.template)
	}
	if !card.Complete() {
		return nil, fmt.Errorf("%w: template customer %s has no general, customer or VAT posting group", ErrInvalidInput, p.template)
	}
	p.groups = card
	return card, nil
}

// ensurePostable gives a customer the template's posting groups where it has
// none. Groups somebody chose are left alone.
func (p *businessCentralProvider) ensurePostable(ctx context.Context, no string) error {
	card, err := p.client.CustomerCard(ctx, no)
	if err != nil {
		return err
	}
	if card == nil {
		return fmt.Errorf("%w: customer %s", ErrNotFound, no)
	}
	if card.Complete() {
		return nil
	}
	tpl, err := p.templateGroups(ctx)
	if err != nil {
		return err
	}
	set := *card
	if set.GenBusPostingGroup == "" {
		set.GenBusPostingGroup = tpl.GenBusPostingGroup
	}
	if set.CustomerPostingGroup == "" {
		set.CustomerPostingGroup = tpl.CustomerPostingGroup
	}
	if set.VatBusPostingGroup == "" {
		set.VatBusPostingGroup = tpl.VatBusPostingGroup
	}
	return p.client.SetPostingGroups(ctx, card.ID, set)
}

func (p *businessCentralProvider) CreateCustomer(ctx context.Context, input CreateCustomerInput) (*Customer, error) {
	// Before the create: a customer that can then not be finished would be
	// found by e-mail next time and fail at posting instead.
	if _, err := p.templateGroups(ctx); err != nil {
		return nil, p.wrap("CreateCustomer", err)
	}
	if known, err := p.companyByVATNumber(ctx, input.Name, input.VATRegNo); err != nil {
		return nil, p.wrap("CreateCustomer", err)
	} else if known != nil {
		if err := p.ensurePostable(ctx, known.Number); err != nil {
			return nil, p.wrap("CreateCustomer", fmt.Errorf("set posting groups: %w", err))
		}
		return mapBCCustomer(known), nil
	}
	in := businesscentral.Customer{
		DisplayName:  clip(input.Name, 100),
		Type:         "Person",
		AddressLine1: clip(input.Address, 100),
		City:         clip(input.City, 30),
		State:        clip(input.County, 30),
		PostalCode:   clip(input.PostalCode, 20),
		PhoneNumber:  bcPhone(input.Phone),
		Email:        clip(input.Email, 80),
		Country:      p.knownCountry(ctx, input.CountryCode),
	}
	if input.VATRegNo != "" || looksLikeCompanyCode(input.RegNo) {
		in.Type = "Company"
		in.TaxRegistrationNumber = clip(input.VATRegNo, 20)
	}
	created, err := p.client.CreateCustomer(ctx, in)
	if err != nil {
		return nil, p.wrap("CreateCustomer", err)
	}
	if err := p.ensurePostable(ctx, created.Number); err != nil {
		if derr := p.client.DeleteCustomer(context.WithoutCancel(ctx), created.ID); derr != nil {
			slog.Warn("business central: could not remove a customer left without posting groups", "customer", created.Number, "error", derr)
		}
		return nil, p.wrap("CreateCustomer", fmt.Errorf("set posting groups: %w", err))
	}
	return mapBCCustomer(created), nil
}

// companyByVATNumber finds the card a company already has. The caller looks a
// customer up by e-mail, and one company is often billed under several contact
// addresses. The name must agree too: a municipality's schools or the members
// of a VAT group share one number and are different payers.
func (p *businessCentralProvider) companyByVATNumber(ctx context.Context, name, vat string) (*businesscentral.Customer, error) {
	vat = clip(vat, 20)
	if vat == "" {
		return nil, nil
	}
	// By name, then compared: Business Central cannot filter on the VAT number.
	found, err := p.client.ListCustomers(ctx, "displayName eq "+businesscentral.Quote(clip(name, 100)))
	if err != nil {
		return nil, err
	}
	for i := range found {
		if strings.EqualFold(strings.TrimSpace(found[i].TaxRegistrationNumber), vat) {
			return &found[i], nil
		}
	}
	return nil, nil
}

// looksLikeCompanyCode tells an Estonian registry code (8 digits) from a
// personal code (11 digits), which must never become a company card.
func looksLikeCompanyCode(s string) bool {
	s = strings.TrimSpace(s)
	return len(s) == 8 && digitsOnly.MatchString(s)
}

var digitsOnly = regexp.MustCompile(`^\d+$`)

// knownCountry answers the code only if Business Central has it: an unknown one
// refuses the whole customer.
func (p *businessCentralProvider) knownCountry(ctx context.Context, code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.countries == nil {
		codes, err := p.client.ListCountries(ctx)
		if err != nil {
			return ""
		}
		p.countries = make(map[string]bool, len(codes))
		for _, c := range codes {
			p.countries[strings.ToUpper(c)] = true
		}
	}
	if p.countries[code] {
		return code
	}
	return ""
}

// bcPhone keeps what Business Central accepts; it refuses a card whose phone
// number contains a letter.
func bcPhone(s string) string {
	out := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || strings.ContainsRune("+-() ", r) {
			return r
		}
		return -1
	}, s)
	return clip(strings.TrimSpace(out), 30)
}

// clip shortens to n characters as Business Central counts them, never inside
// one: it counts UTF-16 units, so an emoji is two.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	units := 0
	for i, r := range s {
		if units += utf16.RuneLen(r); units > n {
			return strings.TrimSpace(s[:i])
		}
	}
	return s
}

func (p *businessCentralProvider) customerByNumber(ctx context.Context, no string) (*businesscentral.Customer, error) {
	no = strings.TrimSpace(no)
	if no == "" {
		return nil, fmt.Errorf("%w: customer number is empty", ErrInvalidInput)
	}
	found, err := p.client.ListCustomers(ctx, "number eq "+businesscentral.Quote(no))
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("%w: customer %s", ErrNotFound, no)
	}
	return &found[0], nil
}

func (p *businessCentralProvider) UpdateCustomer(ctx context.Context, input UpdateCustomerInput) error {
	cur, err := p.customerByNumber(ctx, input.ID)
	if err != nil {
		return p.wrap("UpdateCustomer", err)
	}
	fields := map[string]any{}
	set := func(key string, v *string, n int) {
		if v != nil {
			fields[key] = clip(*v, n)
		}
	}
	set("displayName", input.Name, 100)
	set("email", input.Email, 80)
	set("addressLine1", input.Address, 100)
	set("city", input.City, 30)
	set("postalCode", input.PostalCode, 20)
	set("taxRegistrationNumber", input.VATRegNo, 20)
	if input.Phone != nil {
		fields["phoneNumber"] = bcPhone(*input.Phone)
	}
	if input.CountryCode != nil {
		if c := p.knownCountry(ctx, *input.CountryCode); c != "" {
			fields["country"] = c
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return p.wrap("UpdateCustomer", p.client.UpdateCustomer(ctx, cur.ID, fields))
}

func (p *businessCentralProvider) ListCustomers(ctx context.Context, _ ListCustomersInput) ([]Customer, error) {
	rows, err := p.client.ListCustomers(ctx, "")
	if err != nil {
		return nil, p.wrap("ListCustomers", err)
	}
	out := make([]Customer, len(rows))
	for i := range rows {
		out[i] = *mapBCCustomer(&rows[i])
	}
	return out, nil
}

func (p *businessCentralProvider) GetCustomer(ctx context.Context, id string) (*Customer, error) {
	c, err := p.customerByNumber(ctx, id)
	if err != nil {
		return nil, p.wrap("GetCustomer", err)
	}
	return mapBCCustomer(c), nil
}

func (p *businessCentralProvider) FindCustomerByEmail(ctx context.Context, email string) (*Customer, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, p.wrap("FindCustomerByEmail", ErrNotFound)
	}
	rows, err := p.client.ListCustomers(ctx, "email eq "+businesscentral.Quote(email))
	if err != nil {
		return nil, p.wrap("FindCustomerByEmail", err)
	}
	for i := range rows {
		if strings.EqualFold(strings.TrimSpace(rows[i].Email), email) {
			if err := p.ensurePostable(ctx, rows[i].Number); err != nil {
				return nil, p.wrap("FindCustomerByEmail", err)
			}
			return mapBCCustomer(&rows[i]), nil
		}
	}
	return nil, p.wrap("FindCustomerByEmail", ErrNotFound)
}

func mapBCCustomer(c *businesscentral.Customer) *Customer {
	return &Customer{
		ID: c.Number, Name: c.DisplayName, VATRegNo: c.TaxRegistrationNumber, Email: c.Email, Phone: c.PhoneNumber,
		Address: c.AddressLine1, City: c.City, County: c.State, PostalCode: c.PostalCode, CountryCode: c.Country, Currency: c.CurrencyCode,
	}
}

// --- Invoices ---

// bcDocument is what the two sales documents share on the way out.
type bcDocument struct {
	op         string
	register   string
	customerNo string
	externalNo string
	header     map[string]any
	lines      []CreateInvoiceLineInput // quantities signed the way the document wants them
	total      decimal.Decimal          // gross, positive; zero = not stated
	// total of the lines before VAT, for a caller that states no gross
	net decimal.Decimal
}

func (p *businessCentralProvider) CreateInvoice(ctx context.Context, input CreateInvoiceInput) (*Invoice, error) {
	header := map[string]any{}
	putIf(header, "invoiceDate", bcDate(input.DocDate))
	putIf(header, "postingDate", bcDate(input.DocDate))
	putIf(header, "dueDate", bcDate(input.DueDate))
	putIf(header, "customerPurchaseOrderReference", clip(input.RefNo, 35))
	doc := bcDocument{
		op: "CreateInvoice", register: businesscentral.Invoices, customerNo: input.CustomerID, externalNo: input.InvoiceNo,
		header: header, lines: bcSignOnQuantity(input.Lines, false), total: input.TotalWithVAT, net: input.TotalAmount,
	}
	posted, err := p.postDocument(ctx, doc)
	if err != nil {
		return nil, p.wrap(doc.op, err)
	}
	return mapBCInvoice(posted), nil
}

// CreateCreditNote posts a sales credit memo. OriginalInvoiceNo is the original
// invoice's Business Central GUID.
//
// While the original is open the memo is tied to it and takes its balance down.
// Business Central refuses that tie once the invoice is closed, so a paid one is
// credited without it, and the memo stays on the customer as open credit, which
// is what the customer is owed.
func (p *businessCentralProvider) CreateCreditNote(ctx context.Context, input CreateCreditNoteInput) (*Invoice, error) {
	header := map[string]any{}
	putIf(header, "creditMemoDate", bcDate(input.DocDate))
	postingDate := bcDate(input.DocDate)
	doc := bcDocument{
		op: "CreateCreditNote", register: businesscentral.CreditMemos, customerNo: input.CustomerID, externalNo: input.InvoiceNo,
		header: header, lines: bcSignOnQuantity(input.Lines, bcLinesNet(input.Lines).IsNegative()), total: input.TotalWithVAT.Abs(), net: input.TotalAmount.Abs(),
	}
	if id := strings.TrimSpace(input.OriginalInvoiceNo); id != "" {
		orig, err := p.client.GetDocument(ctx, businesscentral.Invoices, id)
		if err != nil {
			return nil, p.wrap(doc.op, fmt.Errorf("read the credited invoice: %w", err))
		}
		if orig.CustomerNumber != "" {
			doc.customerNo = orig.CustomerNumber
		}
		if orig.Status == businesscentral.StatusOpen && orig.RemainingAmount.IsPositive() {
			header["invoiceId"] = orig.ID
			// A memo posted before the invoice it closes is refused.
			postingDate = max(postingDate, orig.PostingDate)
		}
	}
	putIf(header, "postingDate", postingDate)
	posted, err := p.postDocument(ctx, doc)
	if err != nil {
		return nil, p.wrap(doc.op, err)
	}
	inv := mapBCInvoice(posted)
	inv.TotalAmount, inv.TaxAmount = inv.TotalAmount.Neg(), inv.TaxAmount.Neg()
	return inv, nil
}

// postDocument makes the draft, checks its total against what was billed, and
// posts it. Nothing is posted that disagrees: a posted document cannot be
// corrected over the API, a draft costs nothing.
func (p *businessCentralProvider) postDocument(ctx context.Context, d bcDocument) (*businesscentral.SalesDocument, error) {
	cust, err := p.customerByNumber(ctx, d.customerNo)
	if err != nil {
		return nil, err
	}
	d.header["customerId"] = cust.ID
	if d.externalNo != "" {
		if len([]rune(d.externalNo)) > 35 {
			return nil, fmt.Errorf("%w: document number %q is longer than Business Central's 35 characters", ErrInvalidInput, d.externalNo)
		}
		d.header["externalDocumentNumber"] = d.externalNo
		// Business Central accepts the same external number twice, so a retry
		// after a lost answer has to look first.
		held, err := p.adoptExisting(ctx, d)
		if err != nil || held != nil {
			return held, err
		}
	}
	lines, err := p.documentLines(ctx, d.lines)
	if err != nil {
		return nil, err
	}
	draft, err := p.client.CreateDraft(ctx, d.register, d.header, lines)
	if err != nil {
		return nil, bcExplainRefusal(err, lines)
	}
	if !d.total.IsZero() && !draft.TotalAmountIncludingTax.Equal(d.total) {
		first := draft
		p.dropDraft(ctx, d.register, first.ID)
		if draft, err = p.draftIncludingVAT(ctx, d, lines, first.TotalAmountIncludingTax); err != nil {
			return nil, err
		}
	}
	if err := p.client.PostDocument(ctx, d.register, draft.ID); err != nil {
		// Only a refusal means it was not posted. After a lost connection the
		// draft may be a posted invoice by now, and the retry will find it.
		if businesscentral.StatusOf(err) != 0 {
			p.dropDraft(ctx, d.register, draft.ID)
		}
		return nil, fmt.Errorf("post: %w", err)
	}
	posted, err := p.client.GetDocument(ctx, d.register, draft.ID)
	if err != nil {
		// It is in the books. Answering an error would have the caller send it
		// again, so answer what is known.
		slog.Warn("business central: document posted but could not be read back", "id", draft.ID, "error", err)
		return draft, nil
	}
	return posted, nil
}

func (p *businessCentralProvider) adoptExisting(ctx context.Context, d bcDocument) (*businesscentral.SalesDocument, error) {
	rows, err := p.client.ListDocuments(ctx, d.register, "externalDocumentNumber eq "+businesscentral.Quote(d.externalNo))
	if err != nil {
		return nil, err
	}
	for i := range rows {
		r := &rows[i]
		switch {
		case r.Posted():
			if r.CustomerNumber != d.customerNo || (!d.total.IsZero() && !r.TotalAmountIncludingTax.Equal(d.total)) {
				return nil, fmt.Errorf("%w: Business Central already has document %s with external number %s, for customer %s and %s; it is not the one being sent",
					ErrInvalidInput, r.Number, d.externalNo, r.CustomerNumber, r.TotalAmountIncludingTax.StringFixed(2))
			}
			return r, nil
		case r.Status == businesscentral.StatusDraft && r.CustomerNumber == d.customerNo:
			// Left by an attempt that stopped before posting.
			if err := p.client.DeleteDraft(ctx, d.register, r.ID); err != nil {
				return nil, fmt.Errorf("remove an unfinished draft: %w", err)
			}
		case r.Status == businesscentral.StatusInReview:
			return nil, fmt.Errorf("%w: document %s is waiting for approval in Business Central", ErrInvalidInput, r.Number)
		}
	}
	return nil, nil
}

func (p *businessCentralProvider) dropDraft(ctx context.Context, register, id string) {
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if err := p.client.DeleteDraft(dctx, register, id); err != nil {
		slog.Warn("business central: could not delete an unposted draft", "id", id, "error", err)
	}
}

// draftIncludingVAT rebuilds a document whose total came out a cent or two away
// from the one billed, with each line's price including VAT. The caller rounds
// VAT per line, Business Central once per rate; stating the gross per line makes
// both arrive at the same total, and the VAT is then taken out of it.
//
// It closes a rounding gap only. A larger one is a real disagreement (a wrong
// VAT code), and is refused.
func (p *businessCentralProvider) draftIncludingVAT(ctx context.Context, d bcDocument, lines []businesscentral.SalesLineInput, got decimal.Decimal) (*businesscentral.SalesDocument, error) {
	mismatch := fmt.Errorf("%w: Business Central totals this document %s, the invoice says %s; check the VAT code on its lines",
		ErrInvalidInput, got.StringFixed(2), d.total.StringFixed(2))
	limit := decimal.New(int64(len(lines))+1, -2)
	if got.Sub(d.total).Abs().GreaterThan(limit) {
		return nil, mismatch
	}
	gross := make([]decimal.Decimal, len(lines))
	sum, largest := decimal.Zero, 0
	for i, l := range d.lines {
		net := l.Quantity.Mul(l.UnitPrice).Round(2)
		gross[i] = net.Add(net.Mul(l.TaxRate).Div(decimal.NewFromInt(100)).Round(2))
		sum = sum.Add(gross[i])
		if gross[i].Abs().GreaterThan(gross[largest].Abs()) {
			largest = i
		}
	}
	diff := d.total.Sub(sum)
	if diff.Abs().GreaterThan(limit) {
		return nil, mismatch
	}
	gross[largest] = gross[largest].Add(diff)

	draft, err := p.client.CreateDraft(ctx, d.register, d.header, nil)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*businesscentral.SalesDocument, error) {
		p.dropDraft(ctx, d.register, draft.ID)
		return nil, err
	}
	if err := p.client.SetPricesIncludeVAT(ctx, draft.ID); err != nil {
		return fail(fmt.Errorf("switch to prices including VAT: %w", err))
	}
	for i, l := range lines {
		if !l.Quantity.IsZero() {
			l.UnitPrice = gross[i].DivRound(l.Quantity, 5)
		}
		if err := p.client.AddLine(ctx, d.register, draft.ID, l); err != nil {
			return fail(err)
		}
	}
	full, err := p.client.GetDocument(ctx, d.register, draft.ID)
	if err != nil {
		return fail(err)
	}
	if !full.TotalAmountIncludingTax.Equal(d.total) {
		return fail(mismatch)
	}
	return full, nil
}

// documentLines turns the caller's lines into item or ledger-account lines. A
// code Business Central has as an item is an item line, whose revenue account
// comes from the item's own posting groups; otherwise the line books straight to
// its account.
func (p *businessCentralProvider) documentLines(ctx context.Context, in []CreateInvoiceLineInput) ([]businesscentral.SalesLineInput, error) {
	out := make([]businesscentral.SalesLineInput, 0, len(in))
	for _, l := range in {
		row := businesscentral.SalesLineInput{
			Description: clip(firstNonEmpty(l.Description, l.Code), 100),
			Quantity:    l.Quantity, UnitPrice: l.UnitPrice, TaxCode: strings.TrimSpace(l.TaxID),
		}
		code, account := strings.TrimSpace(l.Code), strings.TrimSpace(l.AccountCode)
		known := false
		if code != "" {
			var err error
			if known, err = p.itemExists(ctx, code); err != nil {
				return nil, err
			}
		}
		switch {
		case known:
			row.LineType, row.LineObjectNumber = businesscentral.LineItem, code
		case account != "":
			row.LineType, row.LineObjectNumber = businesscentral.LineAccount, account
		case code != "":
			return nil, fmt.Errorf("%w: Business Central has no item %q, and no sales account is set for it", ErrInvalidInput, code)
		default:
			return nil, fmt.Errorf("%w: line %q has no article and no sales account", ErrInvalidInput, l.Description)
		}
		out = append(out, row)
	}
	return out, nil
}

var bcVATSetup = regexp.MustCompile(`VAT Posting Setup.*VAT Bus\. Posting Group='([^']*)',\s*VAT Prod\. Posting Group='([^']*)'`)

// bcExplainRefusal words the refusal clubs meet first: Business Central takes no
// sales line on an account without a VAT product posting group, whatever tax
// group the line carries, and its own message does not say which account it means.
func bcExplainRefusal(err error, lines []businesscentral.SalesLineInput) error {
	var refused *businesscentral.APIError
	if !errors.As(err, &refused) {
		return err
	}
	m := bcVATSetup.FindStringSubmatch(refused.Message)
	if m == nil {
		return err
	}
	var accounts []string
	for _, l := range lines {
		if l.LineType == businesscentral.LineAccount && !slices.Contains(accounts, l.LineObjectNumber) {
			accounts = append(accounts, l.LineObjectNumber)
		}
	}
	explained := *refused
	switch {
	case m[2] != "":
		explained.Message = fmt.Sprintf("the VAT Posting Setup in Business Central has no row for customer group %q with product group %q. The accountant has to add it there, then sync again", m[1], m[2])
	case len(accounts) == 1:
		explained.Message = fmt.Sprintf("account %s has no VAT product posting group in Business Central. Set the group on the account there, or choose another sales account for the article, then sync again", accounts[0])
	case len(accounts) > 1:
		explained.Message = fmt.Sprintf("one of the accounts %s has no VAT product posting group in Business Central. Set the group on the account there, or choose another sales account for the article, then sync again", strings.Join(accounts, ", "))
	default:
		return err
	}
	return &explained
}

func (p *businessCentralProvider) itemExists(ctx context.Context, code string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.items == nil {
		rows, err := p.client.ListItems(ctx)
		if err != nil {
			return false, err
		}
		p.items = make(map[string]bool, len(rows))
		for _, it := range rows {
			if !it.Blocked {
				p.items[strings.ToLower(it.Number)] = true
			}
		}
	}
	return p.items[strings.ToLower(code)], nil
}

// bcSignOnQuantity puts a discount's minus on the quantity, the way Business
// Central writes a returned or deducted line, and turns a credit note's
// negative lines positive, since a credit memo is negative by being one.
func bcSignOnQuantity(in []CreateInvoiceLineInput, flip bool) []CreateInvoiceLineInput {
	out := make([]CreateInvoiceLineInput, len(in))
	for i, l := range in {
		if l.UnitPrice.IsNegative() {
			l.UnitPrice, l.Quantity = l.UnitPrice.Neg(), l.Quantity.Neg()
		}
		if flip {
			l.Quantity = l.Quantity.Neg()
		}
		out[i] = l
	}
	return out
}

func bcLinesNet(in []CreateInvoiceLineInput) decimal.Decimal {
	sum := decimal.Zero
	for _, l := range in {
		sum = sum.Add(l.Quantity.Mul(l.UnitPrice))
	}
	return sum
}

func (p *businessCentralProvider) GetInvoice(ctx context.Context, id string) (*Invoice, error) {
	d, err := p.client.GetDocument(ctx, businesscentral.Invoices, id)
	if err != nil && IsNotFound(p.wrap("GetInvoice", err)) {
		d, err = p.client.GetDocument(ctx, businesscentral.CreditMemos, id) // a credit note lives in its own register
	}
	if err != nil {
		return nil, p.wrap("GetInvoice", err)
	}
	return mapBCInvoice(d), nil
}

func (p *businessCentralProvider) GetInvoicePDF(ctx context.Context, id string, _ bool) (*InvoicePDF, error) {
	raw, err := p.client.InvoicePDF(ctx, id)
	if err != nil {
		return nil, p.wrap("GetInvoicePDF", err)
	}
	return &InvoicePDF{FileName: "invoice-" + id + ".pdf", FileContent: raw}, nil
}

// ListInvoices answers posted invoices only; a draft is not in the books yet.
func (p *businessCentralProvider) ListInvoices(ctx context.Context, input ListInvoicesInput) ([]Invoice, error) {
	var conds []string
	if !input.PeriodStart.IsZero() {
		conds = append(conds, "postingDate ge "+bcDate(input.PeriodStart))
	}
	if !input.PeriodEnd.IsZero() {
		conds = append(conds, "postingDate le "+bcDate(input.PeriodEnd))
	}
	if input.CustomerCode != "" {
		conds = append(conds, "customerNumber eq "+businesscentral.Quote(input.CustomerCode))
	}
	rows, err := p.client.ListDocuments(ctx, businesscentral.Invoices, strings.Join(conds, " and "))
	if err != nil {
		return nil, p.wrap("ListInvoices", err)
	}
	out := make([]Invoice, 0, len(rows))
	for i := range rows {
		if rows[i].Posted() {
			out = append(out, *mapBCInvoice(&rows[i]))
		}
	}
	return out, nil
}

func (p *businessCentralProvider) FindInvoiceByRef(ctx context.Context, refStr string) (*Invoice, error) {
	refStr = strings.TrimSpace(refStr)
	if refStr == "" {
		return nil, p.wrap("FindInvoiceByRef", ErrNotFound)
	}
	rows, err := p.client.ListDocuments(ctx, businesscentral.Invoices, "customerPurchaseOrderReference eq "+businesscentral.Quote(refStr))
	if err != nil {
		return nil, p.wrap("FindInvoiceByRef", err)
	}
	for i := range rows {
		if rows[i].Posted() {
			return mapBCInvoice(&rows[i]), nil
		}
	}
	return nil, p.wrap("FindInvoiceByRef", ErrNotFound)
}

func (p *businessCentralProvider) DeleteInvoice(ctx context.Context, id string) error {
	d, err := p.client.GetDocument(ctx, businesscentral.Invoices, id)
	if err != nil {
		return p.wrap("DeleteInvoice", err)
	}
	if d.Status != businesscentral.StatusDraft {
		return p.unsupported("DeleteInvoice", "a posted invoice is undone with a credit note")
	}
	return p.wrap("DeleteInvoice", p.client.DeleteDraft(ctx, businesscentral.Invoices, id))
}

// mapBCInvoice: Paid here is Business Central's "nothing left to pay". Its
// remaining amount falls with credit memos and applied prepayments as well as
// with money, so PaidAmount is what is settled, not what was received.
func mapBCInvoice(d *businesscentral.SalesDocument) *Invoice {
	inv := &Invoice{
		ID: d.ID, Number: d.Number, CustomerName: d.CustomerName, CustomerID: d.CustomerNumber,
		DocDate: parseBCDate(firstNonEmpty(d.InvoiceDate, d.CreditMemoDate)), DueDate: parseBCDate(d.DueDate),
		TotalAmount: d.TotalAmountIncludingTax, TaxAmount: d.TotalTaxAmount, Currency: d.CurrencyCode,
		ReferenceNo: d.Reference, Status: InvoiceStatusUnpaid,
	}
	if d.Posted() && d.InvoiceDate != "" {
		inv.PaidAmount = d.TotalAmountIncludingTax.Sub(d.RemainingAmount)
		switch {
		case !d.RemainingAmount.IsPositive():
			inv.Paid, inv.Status = true, InvoiceStatusPaid
		case inv.PaidAmount.IsPositive():
			inv.Status = InvoiceStatusPartial
		}
	}
	for _, l := range d.Lines {
		inv.Lines = append(inv.Lines, InvoiceLine{
			ID: l.ID, Description: l.Description, Quantity: l.Quantity, UnitPrice: l.UnitPrice, TaxID: l.TaxCode, TaxPct: l.TaxPercent,
			AmountExclVat: l.NetAmount, AmountInclVat: l.NetAmountIncluding, VatAmount: l.NetTaxAmount,
		})
	}
	return inv
}

func bcDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(businesscentral.DateFormat)
}

func parseBCDate(s string) time.Time {
	t, err := time.Parse(businesscentral.DateFormat, s)
	if err != nil || t.Year() < 1900 { // "0001-01-01" is "none"
		return time.Time{}
	}
	return t
}

// --- Receipts ---

// bcDocNoLimit is the length of a journal's document number.
const bcDocNoLimit = 20

func (p *businessCentralProvider) CreatePayment(ctx context.Context, input CreatePaymentInput) error {
	_, err := p.CreateReceipt(ctx, input)
	return err
}

// CreateReceipt books money received for an invoice and answers its customer
// ledger entry. BankID is the bank account's number, InvoiceNo the invoice's
// GUID, CustomerCode the customer's number.
//
// Document (else PaymentNo) becomes the receipt's document number and makes the
// call repeatable: a number already in the customer's ledger is answered, not
// booked again. It is required, because nothing in Business Central stops the
// same receipt being posted twice and nothing over the API can undo one.
func (p *businessCentralProvider) CreateReceipt(ctx context.Context, input CreatePaymentInput) (*CreatedReceipt, error) {
	const op = "CreateReceipt"
	docNo := firstNonEmpty(input.Document, input.PaymentNo)
	id := input.InvoiceNo
	if input.ResolvedInvoice != nil {
		id = input.ResolvedInvoice.ID
	}
	if err := bcCheckReceipt(docNo, input.BankID, input.Amount); err != nil {
		return nil, p.wrap(op, err)
	}
	if id == "" {
		return nil, p.wrap(op, fmt.Errorf("%w: the invoice is required", ErrInvalidInput))
	}
	inv, err := p.client.GetDocument(ctx, businesscentral.Invoices, id)
	if err != nil {
		return nil, p.wrap(op, err)
	}
	if !inv.Posted() {
		return nil, p.wrap(op, fmt.Errorf("%w: invoice %s is %s in Business Central, so nothing can be received for it", ErrInvalidInput, inv.Number, strings.ToLower(inv.Status)))
	}
	line := businesscentral.JournalLine{
		CustomerNo: inv.CustomerNumber, DocumentNo: docNo, DocumentType: businesscentral.DocPayment, Date: input.PaymentDate,
		Description: clip(firstNonEmpty(input.Comment, "Klubio "+firstNonEmpty(inv.ExternalDocumentNumber, inv.Number)), 100),
		Amount:      input.Amount.Neg(), BankAccountNo: input.BankID,
	}
	// A closed invoice takes no more money; the receipt then stays open on the
	// customer, which is where an overpayment belongs. Money that came before the
	// invoice's posting date cannot be applied as it is posted either ("not allowed
	// to apply … an entry with an earlier posting date"): it is booked on its own
	// day, and applied after, on the invoice's.
	early := bcDate(input.PaymentDate) < inv.PostingDate
	if inv.RemainingAmount.IsPositive() && !early {
		line.AppliesToType, line.AppliesToNo = businesscentral.DocInvoice, inv.Number
	}
	e, err := p.bookOnce(ctx, line)
	if err != nil {
		return nil, p.wrap(op, err)
	}
	if left := decimal.Min(e.RemainingAmount.Neg(), inv.RemainingAmount); early && e.Open && left.IsPositive() {
		if err := p.ApplyPrepayment(ctx, ApplyPrepaymentInput{InvoiceNo: inv.ID, PrepaymentNo: docNo, Document: docNo + "A", Amount: left, PaymentDate: input.PaymentDate}); err != nil {
			return nil, err // a repeat finds the receipt booked and only applies it
		}
	}
	return &CreatedReceipt{ID: strconv.Itoa(e.EntryNo), Number: e.DocumentNo, Amount: e.Amount.Neg(), InvoiceID: inv.ID, CustomerID: e.CustomerNo}, nil
}

var errEntryUnread = errors.New("ledger entry not visible yet")

func bcCheckReceipt(docNo, bank string, amount decimal.Decimal) error {
	switch {
	case docNo == "":
		return fmt.Errorf("%w: a receipt needs its own document number", ErrInvalidInput)
	case len([]rune(docNo)) > bcDocNoLimit:
		return fmt.Errorf("%w: document number %q is longer than %d characters", ErrInvalidInput, docNo, bcDocNoLimit)
	case strings.TrimSpace(bank) == "":
		return fmt.Errorf("%w: a bank account is required", ErrInvalidInput)
	case !amount.IsPositive():
		return fmt.Errorf("%w: amount must be positive", ErrInvalidInput)
	}
	return nil
}

func (p *businessCentralProvider) ledgerByDocument(ctx context.Context, customerNo, docNo string) ([]businesscentral.LedgerEntry, error) {
	return p.client.Ledger(ctx, "Document_No eq "+businesscentral.Quote(docNo), "Customer_No eq "+businesscentral.Quote(customerNo))
}

// bookOnce posts one receipt line unless the customer's ledger already has its
// document number. Entries that cancel out were reversed by a person, and do not
// count as booked.
func (p *businessCentralProvider) bookOnce(ctx context.Context, line businesscentral.JournalLine) (*businesscentral.LedgerEntry, error) {
	find := func() (*businesscentral.LedgerEntry, error) {
		rows, err := p.ledgerByDocument(ctx, line.CustomerNo, line.DocumentNo)
		if err != nil {
			return nil, err
		}
		net := decimal.Zero
		for i := range rows {
			net = net.Add(rows[i].Amount)
		}
		if net.IsZero() {
			return nil, nil
		}
		if !net.Equal(line.Amount) {
			return nil, fmt.Errorf("%w: Business Central already has receipt %s for %s, not %s", ErrInvalidInput, line.DocumentNo, net.Neg().StringFixed(2), line.Amount.Neg().StringFixed(2))
		}
		return &rows[len(rows)-1], nil
	}
	if held, err := find(); err != nil || held != nil {
		return held, err
	}
	if err := p.client.PostJournal(ctx, []businesscentral.JournalLine{line}); err != nil {
		return nil, err
	}
	e, err := find()
	if err != nil || e == nil {
		// Booked, but its entry could not be read. The error brings the caller
		// back, and the look above then finds it instead of booking again.
		return nil, fmt.Errorf("receipt %s was posted but its ledger entry could not be read: %w", line.DocumentNo, errors.Join(err, errEntryUnread))
	}
	return e, nil
}

// ListPayments answers the receipts in the customer ledger. Business Central
// does not say over this API which invoice a receipt settled, so InvoiceLinks is
// empty; settle from the invoices' own balance.
func (p *businessCentralProvider) ListPayments(ctx context.Context, input ListPaymentsInput) ([]Payment, error) {
	conds := []string{"Document_Type eq " + businesscentral.Quote(businesscentral.DocPayment)}
	if !input.PeriodStart.IsZero() {
		conds = append(conds, "Posting_Date ge "+bcDate(input.PeriodStart))
	}
	if !input.PeriodEnd.IsZero() {
		conds = append(conds, "Posting_Date le "+bcDate(input.PeriodEnd))
	}
	rows, err := p.client.Ledger(ctx, conds...)
	if err != nil {
		return nil, p.wrap("ListPayments", err)
	}
	out := make([]Payment, len(rows))
	for i, e := range rows {
		out[i] = Payment{
			ID: strconv.Itoa(e.EntryNo), DocumentNo: e.DocumentNo, DocumentDate: parseBCDate(e.PostingDate), Amount: e.Amount.Neg(),
			Currency: e.CurrencyCode, Direction: PaymentDirectionCustomer, CounterPartID: e.CustomerNo, CounterPartName: e.CustomerName,
		}
	}
	return out, nil
}

func (p *businessCentralProvider) DeletePayment(_ context.Context, _ string) error {
	return p.unsupported("DeletePayment", "a posted receipt is reversed by a person in Business Central")
}

// --- Items ---

func (p *businessCentralProvider) CreateItem(_ context.Context, _ CreateItemInput) (*Item, error) {
	return nil, p.unsupported("CreateItem", "items carry posting groups the accountant chooses; create it in Business Central")
}

func (p *businessCentralProvider) UpdateItem(_ context.Context, _ UpdateItemInput) error {
	return p.unsupported("UpdateItem", "items are kept in Business Central")
}

func (p *businessCentralProvider) ListItems(ctx context.Context, _ ListItemsInput) ([]Item, error) {
	rows, err := p.client.ListItems(ctx)
	if err != nil {
		return nil, p.wrap("ListItems", err)
	}
	out := make([]Item, 0, len(rows))
	for _, it := range rows {
		if it.Blocked {
			continue
		}
		t := ItemTypeService
		if it.Type == "Inventory" {
			t = ItemTypeStock
		}
		out = append(out, Item{ID: it.Number, Code: it.Number, Name: it.DisplayName, Type: t, UnitOfMeasure: it.Unit, SalesPrice: it.UnitPrice, TaxID: it.TaxGroupCode})
	}
	return out, nil
}

// --- Purchases (not part of the sales integration) ---

func (p *businessCentralProvider) CreatePurchase(_ context.Context, _ CreatePurchaseInput) (*PurchaseInvoice, error) {
	return nil, p.unsupported("CreatePurchase", "purchases are not synced")
}

func (p *businessCentralProvider) GetPurchase(_ context.Context, _ string) (*PurchaseInvoice, error) {
	return nil, p.unsupported("GetPurchase", "purchases are not synced")
}

func (p *businessCentralProvider) ListPurchases(_ context.Context, _ ListPurchasesInput) ([]PurchaseInvoice, error) {
	return nil, nil
}

func (p *businessCentralProvider) DeletePurchase(_ context.Context, _ string) error {
	return p.unsupported("DeletePurchase", "purchases are not synced")
}

// --- Reference data ---

var bcPercent = regexp.MustCompile(`\d+(?:[.,]\d+)?`)

// ListTaxes answers the VAT product posting groups, whose code a line's TaxID
// names. No standard API states their percentage (it depends on the customer's
// group too), so it is read out of the code or the name: "VAT19", "KM 24%". A
// wrong reading cannot reach the books: a document whose total does not match
// the billed one is never posted.
func (p *businessCentralProvider) ListTaxes(ctx context.Context) ([]Tax, error) {
	rows, err := p.client.ListTaxGroups(ctx)
	if err != nil {
		return nil, p.wrap("ListTaxes", err)
	}
	out := make([]Tax, len(rows))
	for i, g := range rows {
		m := firstNonEmpty(bcPercent.FindString(g.Code), bcPercent.FindString(g.DisplayName))
		pct, _ := decimal.NewFromString(strings.ReplaceAll(m, ",", "."))
		out[i] = Tax{ID: g.Code, Code: g.Code, Name: g.DisplayName, Pct: pct}
	}
	return out, nil
}

func (p *businessCentralProvider) ListAccounts(ctx context.Context) ([]Account, error) {
	rows, err := p.client.ListAccounts(ctx)
	if err != nil {
		return nil, p.wrap("ListAccounts", err)
	}
	out := make([]Account, 0, len(rows))
	for _, a := range rows {
		// Headings and totals, and accounts closed to direct posting, would be
		// refused on a line.
		if a.AccountType != "Posting" || !a.DirectPosting {
			continue
		}
		out = append(out, Account{ID: a.Number, Code: a.Number, Name: a.DisplayName, Active: !a.Blocked, Income: a.Category == "Income"})
	}
	return out, nil
}

func (p *businessCentralProvider) ListBanks(ctx context.Context) ([]Bank, error) {
	rows, err := p.client.ListBankAccounts(ctx)
	if err != nil {
		return nil, p.wrap("ListBanks", err)
	}
	out := make([]Bank, 0, len(rows))
	for _, b := range rows {
		if !b.Blocked {
			out = append(out, Bank{ID: b.Number, Name: b.DisplayName, IBAN: b.IBAN, AccountCode: b.Number, CurrencyCode: b.CurrencyCode})
		}
	}
	return out, nil
}

func (p *businessCentralProvider) ListPaymentTerms(ctx context.Context) ([]PaymentTerm, error) {
	rows, err := p.client.ListPaymentTerms(ctx)
	if err != nil {
		return nil, p.wrap("ListPaymentTerms", err)
	}
	out := make([]PaymentTerm, len(rows))
	for i, t := range rows {
		out[i] = PaymentTerm{Code: t.Code, Label: t.DisplayName}
	}
	return out, nil
}

func (p *businessCentralProvider) ListDimensions(_ context.Context) (*DimensionList, error) {
	return &DimensionList{}, nil
}

func (p *businessCentralProvider) CustomerDebts(_ context.Context, _ string, _ *int) ([]CustomerDebt, error) {
	return nil, p.unsupported("CustomerDebts", "not built")
}

func (p *businessCentralProvider) ListInvoicesSince(ctx context.Context, since, until time.Time) ([]Invoice, error) {
	return p.ListInvoices(ctx, ListInvoicesInput{PeriodStart: since, PeriodEnd: until})
}

func (p *businessCentralProvider) ListPaymentsSince(ctx context.Context, since, until time.Time) ([]Payment, error) {
	return p.ListPayments(ctx, ListPaymentsInput{PeriodStart: since, PeriodEnd: until})
}
