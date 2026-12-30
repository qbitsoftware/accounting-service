package businesscentral

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

const DateFormat = "2006-01-02"

// EmptyID is how v2.0 writes "no reference".
const EmptyID = "00000000-0000-0000-0000-000000000000"

// Line types of a sales document.
const (
	LineItem    = "Item"
	LineAccount = "Account"
)

// Document types of the customer ledger.
const (
	DocPayment    = "Payment"
	DocInvoice    = "Invoice"
	DocCreditMemo = "Credit Memo"
)

type Company struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

type Customer struct {
	ID                    string `json:"id,omitempty"`
	Number                string `json:"number,omitempty"`
	DisplayName           string `json:"displayName,omitempty"`
	Type                  string `json:"type,omitempty"` // Person | Company
	AddressLine1          string `json:"addressLine1,omitempty"`
	City                  string `json:"city,omitempty"`
	State                 string `json:"state,omitempty"`
	Country               string `json:"country,omitempty"`
	PostalCode            string `json:"postalCode,omitempty"`
	PhoneNumber           string `json:"phoneNumber,omitempty"`
	Email                 string `json:"email,omitempty"`
	TaxRegistrationNumber string `json:"taxRegistrationNumber,omitempty"`
	CurrencyCode          string `json:"currencyCode,omitempty"`
}

// CustomerCard is the part of the customer card that decides where a posting
// lands. v2.0 neither shows nor sets it, and a customer made through v2.0 has
// none, so nothing can be posted for that customer until it is filled.
type CustomerCard struct {
	ID                   string `json:"id,omitempty"`
	Number               string `json:"number,omitempty"`
	GenBusPostingGroup   string `json:"genBusPostingGroup"`
	CustomerPostingGroup string `json:"customerPostingGroup"`
	VatBusPostingGroup   string `json:"vatBusPostingGroup"`
}

func (c CustomerCard) Complete() bool {
	return c.GenBusPostingGroup != "" && c.CustomerPostingGroup != "" && c.VatBusPostingGroup != ""
}

// SalesDocument is a sales invoice or a sales credit memo.
type SalesDocument struct {
	ID                      string          `json:"id"`
	Number                  string          `json:"number"`
	ExternalDocumentNumber  string          `json:"externalDocumentNumber"`
	InvoiceDate             string          `json:"invoiceDate"`
	CreditMemoDate          string          `json:"creditMemoDate"`
	PostingDate             string          `json:"postingDate"`
	DueDate                 string          `json:"dueDate"`
	Reference               string          `json:"customerPurchaseOrderReference"`
	CustomerID              string          `json:"customerId"`
	CustomerNumber          string          `json:"customerNumber"`
	CustomerName            string          `json:"customerName"`
	CurrencyCode            string          `json:"currencyCode"`
	Status                  string          `json:"status"`
	RemainingAmount         decimal.Decimal `json:"remainingAmount"`
	TotalAmountExcludingTax decimal.Decimal `json:"totalAmountExcludingTax"`
	TotalTaxAmount          decimal.Decimal `json:"totalTaxAmount"`
	TotalAmountIncludingTax decimal.Decimal `json:"totalAmountIncludingTax"`
	Lines                   []SalesLine     `json:"salesInvoiceLines"`
}

// Statuses of a sales document.
const (
	StatusDraft     = "Draft"
	StatusInReview  = "In Review"
	StatusOpen      = "Open"
	StatusPaid      = "Paid"
	StatusCanceled  = "Canceled"
	StatusCorrected = "Corrective"
)

// Posted: the document is in the ledger and still stands.
func (d *SalesDocument) Posted() bool { return d.Status == StatusOpen || d.Status == StatusPaid }

type SalesLine struct {
	ID                 string          `json:"id"`
	LineType           string          `json:"lineType"`
	LineObjectNumber   string          `json:"lineObjectNumber"`
	Description        string          `json:"description"`
	Quantity           decimal.Decimal `json:"quantity"`
	UnitPrice          decimal.Decimal `json:"unitPrice"`
	TaxCode            string          `json:"taxCode"`
	TaxPercent         decimal.Decimal `json:"taxPercent"`
	NetAmount          decimal.Decimal `json:"netAmount"`
	NetTaxAmount       decimal.Decimal `json:"netTaxAmount"`
	NetAmountIncluding decimal.Decimal `json:"netAmountIncludingTax"`
}

type SalesLineInput struct {
	LineType         string
	LineObjectNumber string
	Description      string
	Quantity         decimal.Decimal
	UnitPrice        decimal.Decimal
	TaxCode          string
}

func (l SalesLineInput) body() map[string]any {
	m := map[string]any{
		"lineType":         l.LineType,
		"lineObjectNumber": l.LineObjectNumber,
		"quantity":         number(l.Quantity),
		"unitPrice":        number(l.UnitPrice),
	}
	if l.Description != "" {
		m["description"] = l.Description
	}
	if l.TaxCode != "" {
		m["taxCode"] = l.TaxCode
	}
	return m
}

// number writes a decimal as a JSON number without passing through a float.
type number decimal.Decimal

func (n number) MarshalJSON() ([]byte, error) { return []byte(decimal.Decimal(n).String()), nil }

type LedgerEntry struct {
	EntryNo         int             `json:"Entry_No"`
	CustomerNo      string          `json:"Customer_No"`
	CustomerName    string          `json:"Customer_Name"`
	PostingDate     string          `json:"Posting_Date"`
	DocumentType    string          `json:"Document_Type"`
	DocumentNo      string          `json:"Document_No"`
	Open            bool            `json:"Open"`
	CurrencyCode    string          `json:"Currency_Code"`
	Amount          decimal.Decimal `json:"Amount"`
	RemainingAmount decimal.Decimal `json:"Remaining_Amount"`
}

type Item struct {
	ID           string          `json:"id"`
	Number       string          `json:"number"`
	DisplayName  string          `json:"displayName"`
	Type         string          `json:"type"`
	Blocked      bool            `json:"blocked"`
	Unit         string          `json:"baseUnitOfMeasureCode"`
	UnitPrice    decimal.Decimal `json:"unitPrice"`
	TaxGroupCode string          `json:"taxGroupCode"`
}

type Account struct {
	ID            string `json:"id"`
	Number        string `json:"number"`
	DisplayName   string `json:"displayName"`
	Category      string `json:"category"`
	Blocked       bool   `json:"blocked"`
	AccountType   string `json:"accountType"`
	DirectPosting bool   `json:"directPosting"`
}

type BankAccount struct {
	ID           string `json:"id"`
	Number       string `json:"number"`
	DisplayName  string `json:"displayName"`
	Blocked      bool   `json:"blocked"`
	CurrencyCode string `json:"currencyCode"`
	IBAN         string `json:"iban"`
}

type TaxGroup struct {
	Code        string `json:"code"`
	DisplayName string `json:"displayName"`
}

type PaymentTerm struct {
	Code        string `json:"code"`
	DisplayName string `json:"displayName"`
	Calculation string `json:"dueDateCalculation"`
}

// --- customers ---

func (c *Client) CreateCustomer(ctx context.Context, in Customer) (*Customer, error) {
	var out Customer
	return &out, c.send(ctx, c.api, http.MethodPost, "customers", in, &out)
}

func (c *Client) UpdateCustomer(ctx context.Context, id string, fields map[string]any) error {
	return c.send(ctx, c.api, http.MethodPatch, "customers("+id+")", fields, nil)
}

func (c *Client) DeleteCustomer(ctx context.Context, id string) error {
	return c.send(ctx, c.api, http.MethodDelete, "customers("+id+")", nil, nil)
}

func (c *Client) ListCustomers(ctx context.Context, f string) ([]Customer, error) {
	q := url.Values{}
	if f != "" {
		q = filter(f)
	}
	return listAt[Customer](ctx, c, c.api, "customers", q)
}

// CustomerCard reads the posting groups; nil when there is no such customer.
func (c *Client) CustomerCard(ctx context.Context, no string) (*CustomerCard, error) {
	return first(listAt[CustomerCard](ctx, c, c.odata, "workflowCustomers", filter("number eq "+Quote(no))))
}

func (c *Client) SetPostingGroups(ctx context.Context, cardID string, from CustomerCard) error {
	from.ID, from.Number = "", ""
	return c.send(ctx, c.odata, http.MethodPatch, "workflowCustomers("+cardID+")", from, nil)
}

func first[T any](v []T, err error) (*T, error) {
	if err != nil || len(v) == 0 {
		return nil, err
	}
	return &v[0], nil
}

// --- sales documents ---

// Register names of the two sales documents.
const (
	Invoices    = "salesInvoices"
	CreditMemos = "salesCreditMemos"
)

func linesName(reg string) string {
	if reg == CreditMemos {
		return "salesCreditMemoLines"
	}
	return "salesInvoiceLines"
}

// CreateDraft makes an unposted document with its lines in one request.
func (c *Client) CreateDraft(ctx context.Context, reg string, header map[string]any, lines []SalesLineInput) (*SalesDocument, error) {
	body := make(map[string]any, len(header)+1)
	for k, v := range header {
		body[k] = v
	}
	if len(lines) > 0 {
		rows := make([]map[string]any, len(lines))
		for i := range lines {
			rows[i] = lines[i].body()
		}
		body[linesName(reg)] = rows
	}
	var out SalesDocument
	if err := c.send(ctx, c.api, http.MethodPost, reg, body, &out); err != nil {
		return nil, err
	}
	// The create answers the header as it stood before the last line's totals.
	return c.GetDocument(ctx, reg, out.ID)
}

// AddLine appends one line to a draft.
func (c *Client) AddLine(ctx context.Context, reg, id string, line SalesLineInput) error {
	return c.send(ctx, c.api, http.MethodPost, reg+"("+id+")/"+linesName(reg), line.body(), nil)
}

// SetPricesIncludeVAT switches an empty draft to prices including VAT; v2.0
// shows the switch but does not let it be set.
func (c *Client) SetPricesIncludeVAT(ctx context.Context, id string) error {
	return c.send(ctx, c.odata, http.MethodPatch, "workflowSalesDocuments("+id+")", map[string]any{"pricesIncludingVat": true}, nil)
}

func (c *Client) GetDocument(ctx context.Context, reg, id string) (*SalesDocument, error) {
	var out SalesDocument
	if err := c.send(ctx, c.api, http.MethodGet, reg+"("+id+")", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListDocuments(ctx context.Context, reg, f string) ([]SalesDocument, error) {
	q := url.Values{}
	if f != "" {
		q = filter(f)
	}
	return listAt[SalesDocument](ctx, c, c.api, reg, q)
}

func (c *Client) PostDocument(ctx context.Context, reg, id string) error {
	return c.send(ctx, c.api, http.MethodPost, reg+"("+id+")/Microsoft.NAV.post", nil, nil)
}

func (c *Client) DeleteDraft(ctx context.Context, reg, id string) error {
	return c.send(ctx, c.api, http.MethodDelete, reg+"("+id+")", nil, nil)
}

func (c *Client) InvoicePDF(ctx context.Context, id string) ([]byte, error) {
	var raw []byte
	return raw, c.send(ctx, c.api, http.MethodGet, "salesInvoices("+id+")/pdfDocument/pdfDocumentContent", nil, &raw)
}

// --- journals ---

// JournalLine is one customer line of a receipt journal.
type JournalLine struct {
	CustomerNo string
	DocumentNo string
	// DocumentType is DocPayment for money, "" for a reallocation.
	DocumentType string
	Date         time.Time
	Description  string
	// Amount is the customer's side: negative for money received.
	Amount decimal.Decimal
	// BankAccountNo is the bank account on the other side; "" for the rows of a
	// reallocation, which balance each other.
	BankAccountNo string
	// AppliesToType/AppliesToNo settle the line against an open entry.
	AppliesToType string
	AppliesToNo   string
}

// journalBatchPrefix starts the name of every batch this client makes. Four
// letters follow, never digits: Business Central counts a batch name ending in
// a digit up by itself after posting.
const journalBatchPrefix = "KLUBIO"

// PostJournal books the lines as one posting.
//
// Each call gets a batch of its own. Posting posts the WHOLE batch, so in a
// shared one two calls at the same moment would book each other's half-written
// lines, and a line the accountant left there would go with them.
func (c *Client) PostJournal(ctx context.Context, lines []JournalLine) error {
	code := journalBatchPrefix + randomLetters(4)
	var batch struct {
		ID string `json:"id"`
	}
	if err := c.send(ctx, c.api, http.MethodPost, "customerPaymentJournals", map[string]any{"code": code, "displayName": "Klubio"}, &batch); err != nil {
		return fmt.Errorf("open receipt journal: %w", err)
	}
	// Deleting takes the unposted lines with it. Detached: a cancelled request
	// must not leave a half-written batch for somebody to post by hand.
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		_ = c.send(dctx, c.api, http.MethodDelete, "customerPaymentJournals("+batch.ID+")", nil, nil)
	}()

	info, err := first(listAt[struct {
		Template string `json:"journalTemplateName"`
		Name     string `json:"name"`
	}](ctx, c, c.odata, "workflowGenJournalBatches", filter("id eq "+batch.ID)))
	if err != nil {
		return fmt.Errorf("read receipt journal: %w", err)
	}
	if info == nil {
		return fmt.Errorf("receipt journal %s is not visible in workflowGenJournalBatches", code)
	}
	for i, l := range lines {
		var row struct {
			ID string `json:"id"`
		}
		if err := c.send(ctx, c.odata, http.MethodPost, "workflowGenJournalLines", map[string]any{
			"journalTemplateName": info.Template,
			"journalBatchName":    info.Name,
			"lineNumber":          (i + 1) * 10000,
			"postingDate":         l.Date.Format(DateFormat),
			"documentNumber":      l.DocumentNo,
			"accountType":         "Customer",
			"accountNumber":       l.CustomerNo,
		}, &row); err != nil {
			return fmt.Errorf("journal line: %w", err)
		}
		// One field at a time: Business Central validates in the order sent, and
		// each of these resets something the next one sets.
		type step map[string]any
		steps := []step{}
		if l.DocumentType != "" {
			steps = append(steps, step{"documentType": l.DocumentType})
		}
		if l.Description != "" {
			steps = append(steps, step{"description": l.Description})
		}
		if l.BankAccountNo != "" {
			steps = append(steps, step{"balAccountType": "Bank Account"})
		}
		steps = append(steps, step{"balAccountNumber": l.BankAccountNo}, step{"amount": number(l.Amount)})
		if l.AppliesToNo != "" {
			steps = append(steps, step{"appliesToDocType": l.AppliesToType}, step{"appliesToDocNumber": l.AppliesToNo})
		}
		for _, s := range steps {
			if err := c.send(ctx, c.odata, http.MethodPatch, "workflowGenJournalLines("+row.ID+")", s, nil); err != nil {
				for k := range s {
					return fmt.Errorf("journal line %s: %w", k, err)
				}
			}
		}
	}
	return c.send(ctx, c.api, http.MethodPost, "journals("+batch.ID+")/Microsoft.NAV.post", nil, nil)
}

func randomLetters(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = 'A' + b[i]%26
	}
	return string(b)
}

// --- ledger ---

func (c *Client) Ledger(ctx context.Context, conditions ...string) ([]LedgerEntry, error) {
	q := filter(strings.Join(conditions, " and "))
	q.Set("$orderby", "Entry_No")
	return listAt[LedgerEntry](ctx, c, c.odata, "Cust_LedgerEntries", q)
}

// --- registers ---

func (c *Client) ListItems(ctx context.Context) ([]Item, error) {
	return listAt[Item](ctx, c, c.api, "items", nil)
}

func (c *Client) ListAccounts(ctx context.Context) ([]Account, error) {
	return listAt[Account](ctx, c, c.api, "accounts", nil)
}

func (c *Client) ListBankAccounts(ctx context.Context) ([]BankAccount, error) {
	return listAt[BankAccount](ctx, c, c.api, "bankAccounts", nil)
}

func (c *Client) ListTaxGroups(ctx context.Context) ([]TaxGroup, error) {
	return listAt[TaxGroup](ctx, c, c.api, "taxGroups", nil)
}

func (c *Client) ListPaymentTerms(ctx context.Context) ([]PaymentTerm, error) {
	return listAt[PaymentTerm](ctx, c, c.api, "paymentTerms", nil)
}

func (c *Client) ListCountries(ctx context.Context) ([]string, error) {
	rows, err := listAt[struct {
		Code string `json:"code"`
	}](ctx, c, c.api, "countriesRegions", nil)
	out := make([]string, len(rows))
	for i := range rows {
		out[i] = rows[i].Code
	}
	return out, err
}

// Probe reads one row of a register, to learn whether this app may.
func (c *Client) Probe(ctx context.Context, webService bool, register string) error {
	a := addr(c.api)
	if webService {
		a = c.odata
	}
	return c.send(ctx, a, http.MethodGet, register+"?$top=1", nil, nil)
}
