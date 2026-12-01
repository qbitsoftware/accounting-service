package accounting

import (
	"time"

	"github.com/shopspring/decimal"
)

type CreateInvoiceInput struct {
	CustomerID          string
	CustomerName        string
	CustomerRegNo       string
	CustomerVATNo       string
	CustomerEmail       string
	CustomerAddress     string
	CustomerCountryCode string
	CustomerCounty      string // Directo tax region / Asumaa for the inline customer (e.g. "Harjumaa")
	CustomerType        string // Directo customer_type: "0"=company, "1"=private, "2"=government
	// VATZone is Directo's KM maa (sql field `maa`): "0" local, "1" EU,
	// "2" export. It is a DECLARATION classifier, not a tax calculation —
	// which VAT return the document lands in (zone 1 feeds the VD / EC sales
	// list). The tax itself still comes from each line's TaxID. Empty = not
	// sent, and Directo falls back to the customer card's zone, then to local.
	// Directo-only; every other adapter ignores it.
	VATZone string
	DocDate time.Time
	DueDate time.Time
	// SentDate is the date the invoice was actually delivered to the customer by
	// the calling system. Providers that track a delivery state on the document
	// stamp it at creation, so an invoice that already went out from klubio does
	// not sit in the accounting UI marked "not sent". Zero = leave the provider's
	// own default (unsent). Only SimplBooks acts on this today; other adapters
	// ignore it.
	SentDate  time.Time
	InvoiceNo string
	// OfficialNo is the caller's own document number, written to the
	// provider's secondary number field (Excellent Books "Ametlik
	// seerianumber", OfficialSerNr) beside the provider's own SerNr. Empty =
	// not sent. Excellent Books only; other adapters ignore it.
	OfficialNo  string
	RefNo       string
	Currency    string
	Lines       []CreateInvoiceLineInput
	TotalAmount decimal.Decimal // Net subtotal, before tax (for validation)
	// TotalWithVAT is the gross document total the caller has already billed —
	// what the customer owes on the invoice they already hold. Zero = not
	// stated, and every reconciliation that depends on it is then skipped.
	//
	// It exists because the caller and the provider compute a document's VAT
	// from different bases, and neither is wrong: klubio rounds each LINE's VAT
	// to a cent and sums, SimplBooks rounds once over the DOCUMENT's net. Sum of
	// rounded is not rounded of sum, so the two can land a cent apart on
	// identical lines. Stating what was billed lets an adapter reconcile the
	// difference where the provider offers a way (SimplBooks: a rounding line),
	// and report it where it does not.
	TotalWithVAT  decimal.Decimal
	Comment       string
	FooterComment string
	AutoConfirm   bool // If true, sets OKFlag=1 on the invoice (confirms immediately)
	// SuppressEInvoice asks the provider not to e-invoice this document on
	// its own. Directo sends every confirmed invoice through the RIK
	// e-invoice operator to any customer that can receive one unless the
	// invoice says otherwise (rikeinvoice, default yes), so a caller that has
	// already delivered the invoice — or already collected the money — would
	// otherwise have the customer billed a second time. False = provider
	// default. Directo-only; every other adapter ignores it.
	SuppressEInvoice bool
	// PaymentTermCode references a code in the provider's payment-term register
	// (Directo maksetingimus). Forwarded as the invoice's paymentterm attribute.
	// When empty the provider falls back to the customer's default term — which
	// Directo flags as required ("T-tingimus puudu"), so set it.
	PaymentTermCode string
}

// LineDimension represents a dimension to attach to a Merit invoice row.
type LineDimension struct {
	DimID      int    // Dimension type ID
	DimValueID string // Dimension value GUID
	DimCode    string // Dimension value code
}

type CreateInvoiceLineInput struct {
	Code        string
	Description string
	Quantity    decimal.Decimal
	UnitPrice   decimal.Decimal
	// TaxRate is the line's VAT rate as a PERCENT (24 for 24%). TaxID names that
	// rate in the provider's own register and is what actually goes on the wire;
	// this is the number itself, so an adapter can work out what the provider
	// will compute without a round trip to resolve the code. Read only
	// alongside CreateInvoiceInput.TotalWithVAT.
	TaxRate        decimal.Decimal
	TaxID          string
	AccountCode    string
	Type           *int            // Item type: 1=product, 2=package, 3=service (default: 3)
	UOMName        string          // Unit of measure (e.g., "pcs", "hrs", "kg")
	ProjectCode    string          // Merit project code (dimension) — flat field for v1 compat
	CostCenterCode string          // Merit cost center code (dimension) — flat field for v1 compat
	Dimensions     []LineDimension // Merit v2 dimensions array
	// DepartmentCode is Merit's osakond — a register of its own (v1/getdepartments),
	// not one of the v2 dimensions, so it travels as a flat code only. Empty = not
	// sent, which is every caller before the field existed. Merit-only; every
	// other adapter ignores it.
	DepartmentCode string
	// ItemCostAmount is the cost PER UNIT of a stock item (Type 1) going back
	// into stock on a credit note: Merit refuses a stock row of a credit note
	// without it ("Laokaubal X peab olema määratud omahind"), and multiplies
	// it by the quantity (sandbox, 22.11.2026). Zero = not stated, which is
	// every line before the field existed. Merit-only.
	ItemCostAmount decimal.Decimal
}

type CreateCustomerInput struct {
	Name string
	// Code is the customer identifier in the provider's namespace. Optional —
	// most providers (Merit) auto-assign their own ID. Required for Excellent
	// Books when the EB instance has no number series configured for the
	// Customer (CUVc) register; without it EB rejects with error 1557 ("Ei
	// ole määratud numbriseerias"). Caller (klubio) generates a stable code
	// from athlete profile ID / company registry code.
	Code        string
	RegNo       string
	VATRegNo    string
	Email       string
	Phone       string
	Address     string
	City        string
	County      string
	PostalCode  string
	CountryCode string
	Currency    string
	PaymentDays *int
	Contact     string
	RefNoBase   string // Base for per-customer reference number generation in Merit
	// OnAccount is Excellent Books' "prepayments allowed" flag on the customer
	// card (CUVc OnAccount). With it off, Excellent Books refuses a receipt row
	// that parks or draws a prepayment (CUPNr) for the customer — error 1131,
	// it wants an invoice number on the row. nil leaves the card as it is (on
	// create: the company's customer default). Excellent Books only; every
	// other provider ignores it.
	OnAccount *bool
}

type UpdateCustomerInput struct {
	ID          string
	Name        *string
	Email       *string
	Phone       *string
	Address     *string
	City        *string
	PostalCode  *string
	CountryCode *string
	RegNo       *string
	VATRegNo    *string
	RefNoBase   *string // Base for per-customer reference number generation in Merit
	// OnAccount is Excellent Books' "prepayments allowed" flag on the customer
	// card (CUVc OnAccount). With it off, Excellent Books refuses a receipt row
	// that parks or draws a prepayment (CUPNr) for the customer — error 1131,
	// it wants an invoice number on the row. nil leaves the card as it is (on
	// create: the company's customer default). Excellent Books only; every
	// other provider ignores it.
	OnAccount *bool
}

type CreatePaymentInput struct {
	CustomerName string
	CustomerCode string // Customer code/ID — required by Excellent Books receipts; Merit uses CustomerName
	// PaymentNo is the receipt's own document number. REQUIRED for Directo:
	// the XML Direct receipt import rejects documents without a number
	// (result type 12, "Missing document identificator"). Callers should
	// derive it deterministically (e.g. from the invoice number) so retries
	// are idempotent.
	PaymentNo   string
	InvoiceNo   string
	PaymentDate time.Time
	Amount      decimal.Decimal
	Currency    string
	BankID      string
	// AutoConfirm books the receipt immediately (Directo: kinnitatud).
	// An unconfirmed receipt does not settle its invoice.
	AutoConfirm bool

	// The fields below are read only by CreateReceipt — SmartAccounts' (v0.15.0)
	// and Excellent Books' (eb-receipts; Document → header Comment, Comment →
	// row Comment, AccountKind not read). Every other adapter, and every
	// CreatePayment, ignores them, so a caller that never sets them sends
	// exactly what it sent before.

	// AccountKind books the receipt into a cash desk instead of a bank account
	// (SmartAccounts accountType=CASH; BankID then names the cash desk). Zero is
	// a bank account.
	AccountKind PaymentAccountKind
	// Document is written to the receipt's document field, where it is how the
	// caller later recognises the receipt as its own. Empty ⇒ not sent. PaymentNo
	// is deliberately not reused for this: it is Directo's receipt number on a
	// shared input.
	Document string
	// Comment is written to the receipt's comment field. Empty ⇒ not sent.
	Comment string
	// ResolvedInvoice is the provider's own invoice record the caller already
	// holds. When set, CreateReceipt books against it directly — no lookup by
	// number, which is both a request saved and a stronger guard (a number can
	// repeat; an id cannot).
	ResolvedInvoice *ResolvedProviderInvoice
	// ExpectInvoiceID, used when ResolvedInvoice is nil, is the provider id the
	// invoice found by number must have. A different id refuses the receipt
	// before anything is written (ErrProviderInvoiceMismatch).
	ExpectInvoiceID string
}

// PaymentAccountKind names the kind of account a receipt books into.
type PaymentAccountKind string

const (
	// PaymentAccountDefault is a bank account — the only kind before v0.15.0.
	PaymentAccountDefault PaymentAccountKind = ""
	// PaymentAccountCash is a cash desk (SmartAccounts accountType=CASH).
	PaymentAccountCash PaymentAccountKind = "cash"
)

// ResolvedProviderInvoice identifies an invoice in the provider by the
// provider's own ids.
type ResolvedProviderInvoice struct {
	ID         string
	CustomerID string
	Currency   string
}

// ListInvoiceReceiptsInput asks for one customer's receipts, optionally only
// those touching one invoice.
type ListInvoiceReceiptsInput struct {
	// CustomerID is the provider's customer id. Required.
	CustomerID string
	// InvoiceID, when set, keeps only receipts with a row on that invoice.
	InvoiceID string
	// Since/Until bound the receipts' document dates. Zero Since ⇒ 01.01.2000;
	// zero Until ⇒ no upper bound.
	Since, Until time.Time
	// MaxPages caps the read (0 ⇒ 5). A read unfinished at the cap fails rather
	// than returning a part that looks whole.
	MaxPages int
	// WithInvoicePrepayments also returns the prepayments the accountant
	// applied on the customer's invoices themselves (Excellent Books invoice
	// rows of type 6), each as a receipt-shaped record with InvoicePrepayment
	// set, read over the same dates by the invoice's date. Excellent Books
	// only; it costs one more paged read.
	WithInvoicePrepayments bool
}

// PaymentChangesInput asks for every receipt changed (or deleted) in a window.
type PaymentChangesInput struct {
	Since, Until time.Time
	// Precise sends Since to the second (a stored cursor); false sends the date
	// only, as ListPaymentsSince always has.
	Precise bool
	// ClientsOnly restricts the read to customer receipts. Only to be set once
	// it is known not to narrow the deleted list as well (SANDBOX item 5).
	ClientsOnly bool

	// SinceSequence, when set, reads by change sequence instead of the date
	// window (Excellent Books updates_after): every receipt saved or changed
	// after it, whatever its date. A provider that refuses answers
	// ErrChangeFeedUnsupported. Ignored by SmartAccounts.
	SinceSequence string
	// WithDeletions also asks for the receipts deleted after SinceSequence
	// (Excellent Books deletes_after). Only meaningful with SinceSequence.
	WithDeletions bool
	// WithInvoicePrepayments also returns, in Receipts only, the prepayments
	// the accountant applied on invoices themselves (Excellent Books invoice
	// rows of type 6) on invoices dated in the window, each as a
	// receipt-shaped record with InvoicePrepayment set. Only with the date
	// window (not SinceSequence); Excellent Books only.
	WithInvoicePrepayments bool
}

type ListInvoicesInput struct {
	PeriodStart time.Time
	PeriodEnd   time.Time
	// CustomerCode restricts the result to invoices belonging to a specific
	// customer card. Currently honored by Excellent Books only — Merit/Directo
	// ignore it and return the full date-range result.
	CustomerCode string
}

type ListPaymentsInput struct {
	PeriodStart time.Time
	PeriodEnd   time.Time
}

type ListCustomersInput struct{}

type CreateItemInput struct {
	Code                string
	Description         string
	Type                ItemType
	UnitOfMeasure       string
	SalesPrice          decimal.Decimal
	TaxID               string
	SalesAccountCode    string
	PurchaseAccountCode string
}

type UpdateItemInput struct {
	ID               string
	Code             *string
	Description      *string
	SalesPrice       *decimal.Decimal
	TaxID            *string
	SalesAccountCode *string
}

type ListItemsInput struct {
	Code        string
	Description string
	Type        ItemType
}

type CreateCreditNoteInput struct {
	CustomerID          string
	CustomerName        string
	CustomerRegNo       string
	CustomerEmail       string
	CustomerAddress     string
	CustomerCountryCode string
	CustomerCounty      string // Directo tax region / Asumaa for the inline customer
	// VATZone mirrors CreateInvoiceInput.VATZone. Send the same zone the
	// credited invoice carried, or the credit note lands in a different VAT
	// declaration than the document it reverses.
	VATZone string
	DocDate time.Time
	DueDate time.Time
	// SentDate mirrors CreateInvoiceInput.SentDate — the date the credit note was
	// delivered to the customer. Zero = leave the provider's default (unsent).
	SentDate  time.Time
	InvoiceNo string
	// OfficialNo is the caller's own document number, written to the
	// provider's secondary number field (Excellent Books "Ametlik
	// seerianumber", OfficialSerNr) beside the provider's own SerNr. Empty =
	// not sent. Excellent Books only; other adapters ignore it.
	OfficialNo  string
	RefNo       string
	Currency    string
	Lines       []CreateInvoiceLineInput
	TotalAmount decimal.Decimal // must be negative (net subtotal before tax)
	// TotalWithVAT mirrors CreateInvoiceInput's, and matters more here: a credit
	// that does not exactly undo its original leaves a permanent cent on the
	// customer's balance that nothing will ever clear. Verified against
	// SimplBooks — an original of 35.00 was credited -35.01 before this was
	// carried across. State it NEGATIVE, the sign the credit note itself is in.
	TotalWithVAT      decimal.Decimal
	Comment           string
	FooterComment     string
	OriginalInvoiceNo string
	// SuppressEInvoice mirrors CreateInvoiceInput.SuppressEInvoice. A credit
	// note e-invoiced to a customer who never received the original reads as
	// money owed back to them. Directo-only.
	SuppressEInvoice bool
	// PaymentTermCode references a code in the provider's payment-term
	// register (Excellent Books PDVc; e.g. "K" for cash). When set, the
	// adapter forwards it as the invoice's PayDeal field. When empty, the
	// adapter omits the field and the provider falls back to the customer's
	// default payment term.
	PaymentTermCode string
}

type CreatePurchaseInput struct {
	VendorID          string
	VendorName        string
	VendorRegNo       string
	VendorEmail       string
	VendorAddress     string
	VendorCountryCode string
	DocDate           time.Time
	DueDate           time.Time
	BillNo            string
	RefNo             string
	Currency          string
	Lines             []CreateInvoiceLineInput
	Comment           string
	FooterComment     string
}

type ListPurchasesInput struct {
	PeriodStart time.Time
	PeriodEnd   time.Time
}
