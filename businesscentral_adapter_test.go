package accounting

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qbitsoftware/accounting-service/businesscentral"
)

// bcFake is as much of Business Central as the adapter's decisions need: it
// totals documents with VAT rounded once over the document, as the real one
// does, and keeps the ledger entries of posted journals.
type bcFake struct {
	mu       sync.Mutex
	srv      *httptest.Server
	docs     map[string]map[string]any
	lines    map[string][]map[string]any
	ledger   []map[string]any
	journal  []map[string]any
	batches  int
	requests []string
	failPost string // message to refuse the next document post with
	busy     int    // answer this many requests with 409
	groups   map[string]string
	second   string // a second company in the environment
	n        int
}

func newBCFake(t *testing.T) (*bcFake, *Client) { return newBCFakeFor(t, "Klubi AS") }

func newBCFakeFor(t *testing.T, company string) (*bcFake, *Client) {
	f := &bcFake{docs: map[string]map[string]any{}, lines: map[string][]map[string]any{}, groups: map[string]string{"TPL": "INLAND", "C1": "INLAND"}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	businesscentral.SetRetryUnitForTest(t.Cleanup, time.Millisecond)
	c, err := NewClient(Config{Provider: "businesscentral", APIID: "app", APIKey: "secret", Extra: map[string]string{
		BCExtraTenantID: "ten", BCExtraCompany: company, BCExtraTemplateCustomer: "TPL", "base_url": f.srv.URL, "login_url": f.srv.URL,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

var (
	bcByID  = regexp.MustCompile(`^(\w+)\(([^)]+)\)(?:/(.+))?$`)
	bcExt   = regexp.MustCompile(`externalDocumentNumber eq '([^']+)'`)
	bcDocNo = regexp.MustCompile(`Document_No eq '([^']+)'`)
	bcNo    = regexp.MustCompile(`^number eq '([^']+)'`)
	bcName  = regexp.MustCompile(`^displayName eq '([^']+)'`)
)

func (f *bcFake) total(id string) {
	net, tax := dec("0"), dec("0")
	incl, _ := f.docs[id]["incl"].(bool)
	gross := dec("0")
	for _, l := range f.lines[id] {
		amt := dec(fmt.Sprint(l["quantity"])).Mul(dec(fmt.Sprint(l["unitPrice"]))).Round(2)
		gross, net = gross.Add(amt), net.Add(amt)
	}
	if incl {
		tax = gross.Mul(dec("19")).Div(dec("119")).Round(2)
		net = gross.Sub(tax)
	} else {
		tax = net.Mul(dec("0.19")).Round(2)
	}
	d := f.docs[id]
	d["totalAmountExcludingTax"], d["totalTaxAmount"], d["totalAmountIncludingTax"] = json.Number(net.String()), json.Number(tax.String()), json.Number(net.Add(tax).String())
	if d["status"] == "Draft" {
		d["remainingAmount"] = d["totalAmountIncludingTax"]
	}
}

func (f *bcFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(status int, v any) {
		w.WriteHeader(status)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	refuse := func(status int, msg string) {
		answer(status, map[string]any{"error": map[string]any{"code": "x", "message": msg + "  CorrelationId:  1."}})
	}
	rows := func(v ...map[string]any) { answer(200, map[string]any{"value": append([]map[string]any{}, v...)}) }
	if strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token") {
		answer(200, map[string]any{"access_token": "tok", "expires_in": 3600})
		return
	}
	if f.busy > 0 {
		f.busy--
		refuse(409, "deadlocked")
		return
	}
	raw, _ := io.ReadAll(r.Body)
	body := map[string]any{}
	dc := json.NewDecoder(strings.NewReader(string(raw)))
	dc.UseNumber()
	_ = dc.Decode(&body)
	path := r.URL.Path
	if i := strings.Index(path, "/companies(co)/"); i >= 0 {
		path = path[i+len("/companies(co)/"):]
	} else if i := strings.Index(path, "/Company('Klubi AS')/"); i >= 0 {
		path = path[i+len("/Company('Klubi AS')/"):]
	} else if strings.HasSuffix(path, "/companies") {
		all := []map[string]any{{"id": "co", "name": "Klubi AS", "displayName": ""}}
		if f.second != "" {
			all = append(all, map[string]any{"id": "co2", "name": f.second, "displayName": ""})
		}
		rows(all...)
		return
	}
	f.requests = append(f.requests, r.Method+" "+path)
	q := r.URL.Query().Get("$filter")
	m := bcByID.FindStringSubmatch(path)
	switch {
	case path == "customers" && r.Method == "GET":
		if no := bcNo.FindStringSubmatch(q); no != nil {
			rows(map[string]any{"id": "id-" + no[1], "number": no[1], "displayName": "Mari"})
			return
		}
		if strings.Contains(q, "taxRegistrationNumber") {
			refuse(400, "Field 'taxRegistrationNumber' is not filterable.")
			return
		}
		if name := bcName.FindStringSubmatch(q); name != nil && name[1] == "Firma OÜ" {
			rows(map[string]any{"id": "id-C1", "number": "C1", "displayName": name[1], "taxRegistrationNumber": "EE100200300"})
			return
		}
		rows()
	case path == "customers":
		body["id"], body["number"] = "id-C9", "C9"
		answer(201, body)
	case path == "workflowCustomers":
		m := bcNo.FindStringSubmatch(q)
		if m == nil { // the connection test's look
			rows()
			return
		}
		no, g := m[1], f.groups[m[1]]
		rows(map[string]any{"id": "card-" + no, "number": no, "genBusPostingGroup": g, "customerPostingGroup": g, "vatBusPostingGroup": g})
	case m != nil && m[1] == "workflowCustomers":
		f.groups[strings.TrimPrefix(m[2], "card-")] = fmt.Sprint(body["customerPostingGroup"])
		answer(200, body)
	case path == "items":
		rows(map[string]any{"number": "TREENING"})
	case (path == "salesInvoices" || path == "salesCreditMemos") && r.Method == "GET":
		var hit []map[string]any
		for _, d := range f.docs {
			if ext := bcExt.FindStringSubmatch(q); ext == nil || d["externalDocumentNumber"] == ext[1] {
				hit = append(hit, d)
			}
		}
		rows(hit...)
	case path == "salesCreditMemos" && body["customerPurchaseOrderReference"] != nil:
		refuse(400, "The property 'customerPurchaseOrderReference' does not exist on type 'Microsoft.NAV.salesCreditMemo'")
	case path == "salesInvoices" || path == "salesCreditMemos":
		f.n++
		id := fmt.Sprintf("doc-%d", f.n)
		key := "salesInvoiceLines"
		if path == "salesCreditMemos" {
			key = "salesCreditMemoLines"
		}
		in, _ := body[key].([]any)
		delete(body, key)
		body["id"], body["number"], body["status"], body["customerNumber"] = id, fmt.Sprintf("N%d", f.n), "Draft", strings.TrimPrefix(fmt.Sprint(body["customerId"]), "id-")
		f.docs[id] = body
		for _, l := range in {
			f.lines[id] = append(f.lines[id], l.(map[string]any))
		}
		f.total(id)
		answer(201, body)
	case m != nil && (m[1] == "salesInvoices" || m[1] == "salesCreditMemos"):
		d := f.docs[m[2]]
		switch {
		case d == nil:
			refuse(404, "gone")
		case strings.HasSuffix(m[3], "Lines"):
			f.lines[m[2]] = append(f.lines[m[2]], body)
			f.total(m[2])
			answer(201, body)
		case m[3] == "Microsoft.NAV.post":
			if f.failPost != "" {
				refuse(400, f.failPost)
				f.failPost = ""
				return
			}
			d["status"] = "Open"
			answer(204, nil)
		case r.Method == "DELETE":
			delete(f.docs, m[2])
			answer(204, nil)
		default:
			answer(200, d)
		}
	case m != nil && m[1] == "workflowSalesDocuments":
		f.docs[m[2]]["incl"] = body["pricesIncludingVat"]
		answer(200, body)
	case path == "customerPaymentJournals":
		f.batches++
		f.journal = nil
		answer(201, map[string]any{"id": "batch"})
	case m != nil && m[1] == "customerPaymentJournals":
		f.batches--
		answer(204, nil)
	case path == "workflowGenJournalBatches":
		rows(map[string]any{"journalTemplateName": "T", "name": "B"})
	case path == "workflowGenJournalLines":
		body["id"] = fmt.Sprintf("line-%d", len(f.journal))
		f.journal = append(f.journal, body)
		answer(201, body)
	case m != nil && m[1] == "workflowGenJournalLines":
		for _, l := range f.journal {
			if l["id"] == m[2] {
				for k, v := range body {
					l[k] = v
				}
			}
		}
		answer(200, body)
	case m != nil && m[1] == "journals":
		if f.failPost != "" {
			refuse(400, f.failPost)
			f.failPost = ""
			return
		}
		for _, l := range f.journal {
			f.ledger = append(f.ledger, map[string]any{"Entry_No": 100 + len(f.ledger), "Customer_No": l["accountNumber"], "Document_No": l["documentNumber"],
				"Document_Type": l["documentType"], "Amount": l["amount"], "Remaining_Amount": l["amount"], "Open": true, "Posting_Date": l["postingDate"]})
		}
		answer(204, nil)
	case path == "Cust_LedgerEntries":
		var hit []map[string]any
		for _, e := range f.ledger {
			if no := bcDocNo.FindStringSubmatch(q); no == nil || e["Document_No"] == no[1] {
				hit = append(hit, e)
			}
		}
		rows(hit...)
	default:
		refuse(404, "no such thing: "+path)
	}
}

func bcTestInvoice(total string, prices ...string) CreateInvoiceInput {
	day := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	in := CreateInvoiceInput{CustomerID: "C1", InvoiceNo: "K-1", RefNo: "123", DocDate: day, DueDate: day, TotalWithVAT: dec(total)}
	for _, p := range prices {
		in.Lines = append(in.Lines, CreateInvoiceLineInput{Code: "treening", Description: "Treening", Quantity: dec("1"), UnitPrice: dec(p), TaxID: "KM19", TaxRate: dec("19")})
	}
	return in
}

func TestBusinessCentralInvoicePostsOnce(t *testing.T) {
	f, c := newBCFake(t)
	in := bcTestInvoice("119", "100")
	inv, err := c.Invoices.Create(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.Invoices.Create(context.Background(), in)
	if err != nil || again.ID != inv.ID || len(f.docs) != 1 {
		t.Fatalf("a repeat made another document: %v %v, %d held", again, err, len(f.docs))
	}
	in.TotalWithVAT = dec("50")
	if _, err := c.Invoices.Create(context.Background(), in); err == nil {
		t.Fatal("the same number for another amount must be refused, not adopted")
	}
}

func TestBusinessCentralUnfinishedDraftIsReplaced(t *testing.T) {
	f, c := newBCFake(t)
	f.docs["old"] = map[string]any{"id": "old", "status": "Draft", "externalDocumentNumber": "K-1", "customerNumber": "C1"}
	if _, err := c.Invoices.Create(context.Background(), bcTestInvoice("119", "100")); err != nil {
		t.Fatal(err)
	}
	if f.docs["old"] != nil || len(f.docs) != 1 {
		t.Fatalf("held: %v", f.docs)
	}
}

// 2 x 10.02 at 19 %: 1.90 + 1.90 per line, 3.81 over the document.
func TestBusinessCentralRoundingGapIsClosedWithGrossPrices(t *testing.T) {
	f, c := newBCFake(t)
	inv, err := c.Invoices.Create(context.Background(), bcTestInvoice("23.84", "10.02", "10.02"))
	if err != nil {
		t.Fatal(err)
	}
	if !inv.TotalAmount.Equal(dec("23.84")) || len(f.docs) != 1 {
		t.Fatalf("total %s, %d documents held", inv.TotalAmount, len(f.docs))
	}
}

func TestBusinessCentralWrongTotalIsNeverPosted(t *testing.T) {
	f, c := newBCFake(t)
	if _, err := c.Invoices.Create(context.Background(), bcTestInvoice("124", "100")); err == nil {
		t.Fatal("posted with a total nobody billed")
	}
	f.failPost = "The posting date is not within your range of allowed posting dates."
	_, err := c.Invoices.Create(context.Background(), bcTestInvoice("119", "100"))
	if err == nil || !strings.Contains(err.Error(), "allowed posting dates.") || strings.Contains(err.Error(), "CorrelationId") {
		t.Fatalf("Business Central's own reason must reach the caller: %v", err)
	}
	if len(f.docs) != 0 {
		t.Fatalf("a draft was left behind: %v", f.docs)
	}
	for _, r := range f.requests {
		if strings.HasSuffix(r, "post") && f.failPost != "" {
			t.Fatal("posted")
		}
	}
}

func TestBusinessCentralLines(t *testing.T) {
	f, c := newBCFake(t)
	in := bcTestInvoice("31.54", "40", "-13.5")
	in.Lines[1].Code, in.Lines[1].AccountCode = "", "4000"
	inv, err := c.Invoices.Create(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	l := f.lines[inv.ID]
	if fmt.Sprintf("%v %v %v %v %v", l[0]["lineType"], l[1]["lineType"], l[1]["quantity"], l[1]["unitPrice"], l[1]["taxCode"]) != "Item Account -1 13.5 KM19" {
		t.Fatalf("lines: %v", l)
	}
	in = bcTestInvoice("119", "100")
	in.InvoiceNo, in.Lines[0].Code = "K-2", "PUUDUB"
	if _, err := c.Invoices.Create(context.Background(), in); err == nil || !strings.Contains(err.Error(), "PUUDUB") {
		t.Fatalf("an unknown item must be named: %v", err)
	}
}

func TestBusinessCentralVATSetupRefusalIsExplained(t *testing.T) {
	line := func(accounts ...string) (out []businesscentral.SalesLineInput) {
		for _, a := range accounts {
			out = append(out, businesscentral.SalesLineInput{LineType: businesscentral.LineAccount, LineObjectNumber: a})
		}
		return append(out, businesscentral.SalesLineInput{LineType: businesscentral.LineItem, LineObjectNumber: "TREENING"})
	}
	refusal := func(bus, prod string) error {
		return fmt.Errorf("create: %w", &businesscentral.APIError{StatusCode: 400, Message: fmt.Sprintf("The VAT Posting Setup does not exist. Identification fields and values: VAT Bus. Posting Group='%s',VAT Prod. Posting Group='%s'", bus, prod)})
	}
	for _, c := range []struct {
		err   error
		lines []businesscentral.SalesLineInput
		want  string
	}{
		{refusal("INLAND", ""), line("4830"), "account 4830 has no VAT product posting group"},
		{refusal("INLAND", ""), line("4830", "4411", "4830"), "one of the accounts 4830, 4411 has no"},
		{refusal("INLAND", ""), line(), "The VAT Posting Setup does not exist"},
		{refusal("EU", "VAT19"), line("4411"), `customer group "EU" with product group "VAT19"`},
		{&businesscentral.APIError{StatusCode: 429, Message: "slow down"}, line("4830"), "slow down"},
	} {
		got := bcExplainRefusal(c.err, c.lines)
		if !strings.Contains(got.Error(), c.want) || businesscentral.StatusOf(got) != businesscentral.StatusOf(c.err) {
			t.Errorf("want %q, got %v", c.want, got)
		}
	}
}

func TestBusinessCentralCreditNote(t *testing.T) {
	f, c := newBCFake(t)
	ctx := context.Background()
	inv, err := c.Invoices.Create(ctx, bcTestInvoice("119", "100"))
	if err != nil {
		t.Fatal(err)
	}
	in := bcTestInvoice("-119", "-100")
	credit := func(no string) map[string]any {
		cn, err := c.Invoices.CreateCreditNote(ctx, CreateCreditNoteInput{CustomerID: "C1", InvoiceNo: no, RefNo: "12345678901", DocDate: in.DocDate, Lines: in.Lines, TotalWithVAT: in.TotalWithVAT, OriginalInvoiceNo: inv.ID})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := c.Invoices.Get(ctx, cn.ID); err != nil || got.Number != cn.Number {
			t.Fatalf("a credit note is read back by its id: %+v, %v", got, err)
		}
		if !cn.TotalAmount.Equal(dec("-119")) || fmt.Sprint(f.lines[cn.ID][0]["quantity"]) != "1" {
			t.Fatalf("credit note %s, lines %v", cn.TotalAmount, f.lines[cn.ID])
		}
		return f.docs[cn.ID]
	}
	if d := credit("KR-1"); d["invoiceId"] != inv.ID {
		t.Fatalf("an open invoice's credit note must be tied to it: %v", d)
	}
	f.docs[inv.ID]["status"], f.docs[inv.ID]["remainingAmount"] = "Paid", 0
	if d := credit("KR-2"); d["invoiceId"] != nil {
		t.Fatalf("Business Central refuses the tie to a paid invoice: %v", d)
	}
}

func TestBusinessCentralReceiptBooksOnce(t *testing.T) {
	f, c := newBCFake(t)
	ctx := context.Background()
	inv, err := c.Invoices.Create(ctx, bcTestInvoice("119", "100"))
	if err != nil {
		t.Fatal(err)
	}
	in := CreatePaymentInput{InvoiceNo: inv.ID, Document: "KLUBIO-PMT-7", Amount: dec("119"), PaymentDate: time.Now(), BankID: "LHV"}
	first, err := c.Payments.CreateReceipt(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	l := f.journal[0]
	if fmt.Sprintf("%v %v %v %v %v %v", l["amount"], l["balAccountType"], l["balAccountNumber"], l["appliesToDocType"], l["appliesToDocNumber"], l["documentType"]) != "-119 Bank Account LHV Invoice N1 Payment" {
		t.Fatalf("line: %v", l)
	}
	again, err := c.Payments.CreateReceipt(ctx, in)
	if err != nil || again.ID != first.ID || len(f.ledger) != 1 {
		t.Fatalf("a repeat booked again: %v %v, ledger %v", again, err, f.ledger)
	}
	in.Amount = dec("20")
	if _, err := c.Payments.CreateReceipt(ctx, in); err == nil {
		t.Fatal("the same number for another amount must be refused")
	}
	for name, bad := range map[string]CreatePaymentInput{
		"no document": {InvoiceNo: inv.ID, Amount: dec("1"), BankID: "LHV"},
		"too long":    {InvoiceNo: inv.ID, Amount: dec("1"), BankID: "LHV", Document: strings.Repeat("9", 21)},
		"no bank":     {InvoiceNo: inv.ID, Amount: dec("1"), Document: "A"},
	} {
		if _, err := c.Payments.CreateReceipt(ctx, bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	f.failPost = "no"
	in.Document = "KLUBIO-PMT-8"
	if _, err := c.Payments.CreateReceipt(ctx, in); err == nil || f.batches != 0 {
		t.Fatalf("a refused receipt left its journal behind: %v, %d", err, f.batches)
	}
}

func TestBusinessCentralApplyPrepayment(t *testing.T) {
	f, c := newBCFake(t)
	ctx := context.Background()
	inv, err := c.Invoices.Create(ctx, bcTestInvoice("119", "100"))
	if err != nil {
		t.Fatal(err)
	}
	pp, err := c.Prepayments.Create(ctx, CreatePrepaymentInput{CustomerCode: "C1", PrepaymentNo: "KLUBIO-PARK-1", Amount: dec("50"), BankID: "LHV", PaymentDate: time.Now()})
	if err != nil || !pp.Remaining.Equal(dec("50")) {
		t.Fatalf("park: %+v %v", pp, err)
	}
	in := ApplyPrepaymentInput{InvoiceNo: inv.ID, PrepaymentNo: pp.Number, Amount: dec("60"), PaymentDate: time.Now(), Document: "KLUBIO-APPLY-1"}
	if err := c.Prepayments.Apply(ctx, in); err == nil {
		t.Fatal("drew more than was parked")
	}
	in.Amount = dec("50")
	for range 2 {
		if err := c.Prepayments.Apply(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.ledger) != 3 {
		t.Fatalf("want the advance and one application, ledger %v", f.ledger)
	}
	if fmt.Sprintf("%v %v %v %v", f.journal[0]["amount"], f.journal[0]["appliesToDocNumber"], f.journal[1]["amount"], f.journal[1]["appliesToDocNumber"]) != "50 KLUBIO-PARK-1 -50 N1" {
		t.Fatalf("application: %v", f.journal)
	}
}

func TestBusinessCentralNewCustomerGetsPostingGroups(t *testing.T) {
	f, c := newBCFake(t)
	cust, err := c.Customers.Create(context.Background(), CreateCustomerInput{Name: "Mari", Email: "m@example.com", Phone: "+372 555 (isa)"})
	if err != nil {
		t.Fatal(err)
	}
	if cust.ID != "C9" || f.groups["C9"] != "INLAND" || cust.Phone != "+372 555 ()" {
		t.Fatalf("%+v, groups %v", cust, f.groups)
	}
}

// One company under two contact addresses is one card; another payer behind the
// same VAT number is not.
func TestBusinessCentralCompanyIsFoundByVATNumber(t *testing.T) {
	_, c := newBCFake(t)
	for _, in := range []struct{ name, vat, want string }{
		{"Firma OÜ", "ee100200300", "C1"}, {"Teine kool", "EE100200300", "C9"}, {"Firma OÜ", "EE999", "C9"},
	} {
		got, err := c.Customers.Create(context.Background(), CreateCustomerInput{Name: in.name, Email: "x@y.ee", VATRegNo: in.vat})
		if err != nil || got.ID != in.want {
			t.Errorf("%+v: %+v %v", in, got, err)
		}
	}
}

// Business Central counts an emoji as two characters and refuses the whole
// document over one too many.
func TestClipCountsAsBusinessCentralDoes(t *testing.T) {
	for in, want := range map[string]string{"ab🏀cd": "ab🏀", "abc🏀": "abc", "õäöü": "õäöü", "abc def": "abc"} {
		if got := clip(in, 4); got != want {
			t.Errorf("clip(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBusinessCentralCollidedWriteIsRetried(t *testing.T) {
	f, c := newBCFake(t)
	if err := c.TestConnection(context.Background()); err == nil {
		t.Fatal("the fake lacks registers, so the test must name them")
	} else if !strings.Contains(err.Error(), "bankAccounts") || !strings.Contains(err.Error(), "taxGroups") {
		t.Fatalf("all that is missing must be named at once: %v", err)
	}
	f.busy = 2
	if _, err := c.Invoices.Create(context.Background(), bcTestInvoice("119", "100")); err != nil {
		t.Fatal(err)
	}
}

// The same collision also comes back as a plain 400 on a posting.
func TestBusinessCentralDeadlockedPostingIsRetried(t *testing.T) {
	f, c := newBCFake(t)
	f.failPost = "The activity was deadlocked with another user who was modifying the G/L Entry table. Please retry the activity."
	if _, err := c.Invoices.Create(context.Background(), bcTestInvoice("119", "100")); err != nil {
		t.Fatal(err)
	}
	if len(f.docs) != 1 {
		t.Fatalf("%d documents held, want the one invoice", len(f.docs))
	}
}

// Business Central leaves displayName empty on a company nobody renamed, and an
// empty company setting used to match that: the first company got the invoices.
func TestBusinessCentralUnnamedCompanyIsNeverGuessed(t *testing.T) {
	_, c := newBCFakeFor(t, "")
	if _, err := c.Invoices.Create(context.Background(), bcTestInvoice("119", "100")); err != nil {
		t.Fatalf("the only company needs no name: %v", err)
	}
	f, c := newBCFakeFor(t, "")
	f.second = "My Company"
	_, err := c.Invoices.Create(context.Background(), bcTestInvoice("119", "100"))
	if err == nil || !strings.Contains(err.Error(), "Klubi AS, My Company") {
		t.Fatalf("got %v, want a refusal naming both companies", err)
	}
	if len(f.docs) != 0 {
		t.Fatalf("%d documents made in a guessed company", len(f.docs))
	}
	f, c = newBCFakeFor(t, "klubi as")
	f.second = "My Company"
	if _, err := c.Invoices.Create(context.Background(), bcTestInvoice("119", "100")); err != nil {
		t.Fatalf("a named company: %v", err)
	}
}

func TestBusinessCentralAccountsNameTheIncomeOnes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"value":[
			{"number":"0510","displayName":"Leases","category":"Assets","accountType":"Posting","directPosting":true},
			{"number":"4411","displayName":"Fees","category":"Income","accountType":"Posting","directPosting":true},
			{"number":"4999","displayName":"Total income","category":"Income","accountType":"Total","directPosting":true}]}`
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			body = `{"access_token":"tok","expires_in":3600}`
		case strings.HasSuffix(r.URL.Path, "/companies"):
			body = `{"value":[{"id":"co","name":"Klubi AS"}]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c, err := NewClient(Config{Provider: "businesscentral", APIID: "app", APIKey: "secret", Extra: map[string]string{
		BCExtraTenantID: "ten", "base_url": srv.URL, "login_url": srv.URL,
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Taxes.ListAccounts(context.Background())
	if err != nil || len(got) != 2 || got[0].Income || !got[1].Income {
		t.Fatalf("got %+v, %v; want 0510 as no income and 4411 as income", got, err)
	}
}
