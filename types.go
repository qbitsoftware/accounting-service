package accounting

import (
	"time"

	"github.com/shopspring/decimal"
)

type InvoiceStatus string

const (
	InvoiceStatusUnpaid  InvoiceStatus = "unpaid"
	InvoiceStatusPartial InvoiceStatus = "partial"
	InvoiceStatusPaid    InvoiceStatus = "paid"
)

type PaymentDirection string

const (
	PaymentDirectionCustomer     PaymentDirection = "customer"
	PaymentDirectionVendor       PaymentDirection = "vendor"
	PaymentDirectionOtherIncome  PaymentDirection = "other_income"
	PaymentDirectionOtherExpense PaymentDirection = "other_expense"
)

type Invoice struct {
	ID           string
	Number       string
	CustomerName string
	CustomerID   string
	DocDate      time.Time
	DueDate      time.Time
	TotalAmount  decimal.Decimal
	TaxAmount    decimal.Decimal
	PaidAmount   decimal.Decimal
	Currency     string
	Paid         bool
	Status       InvoiceStatus
	ReferenceNo  string
	Lines        []InvoiceLine
	Payments     []InvoicePayment
	// DocType is the provider's document type where it has one (SmartAccounts:
	// "CRE" for a credit invoice, "" for an ordinary one). Other providers "".
	DocType string
	// BaseForCreditInvoiceID is, on a SmartAccounts credit invoice, the id of
	// the invoice it credits.
	BaseForCreditInvoiceID string
}

type InvoiceLine struct {
	ID            string
	Description   string
	Quantity      decimal.Decimal
	UnitPrice     decimal.Decimal
	TaxID         string
	TaxName       string
	TaxPct        decimal.Decimal
	AmountExclVat decimal.Decimal
	AmountInclVat decimal.Decimal
	VatAmount     decimal.Decimal
	AccountCode   string
}

type InvoicePayment struct {
	Date      time.Time
	Amount    decimal.Decimal
	Method    string
	PaymentID string
}

// InvoicePDF represents a PDF document for an invoice.
type InvoicePDF struct {
	FileName    string // Name of the PDF file
	FileContent []byte // Raw PDF bytes (decoded from base64)
}

type Customer struct {
	ID          string
	Name        string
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
	PaymentDays int
	Contact     string
	HomePage    string
	RefNoBase   string // Base for per-customer reference number generation
	// OnAccount is whether the customer card allows prepayments (Excellent
	// Books CUVc OnAccount; see CreateCustomerInput.OnAccount). nil when the
	// provider has no such flag. Excellent Books leaves the field out of a
	// record when it is off, so an Excellent Books customer always answers.
	OnAccount *bool
}

type Payment struct {
	ID              string
	DocumentNo      string
	DocumentDate    time.Time
	Amount          decimal.Decimal
	Currency        string
	Direction       PaymentDirection
	CounterPartID   string
	CounterPartName string
	InvoiceLinks    []PaymentInvoiceLink

	// ExternalPayMode is the provider-specific payment-method identifier:
	// for Excellent Books this is the PayMode code (e.g. "P1", "K"); for
	// Merit it is the BankId GUID. Empty when the provider does not expose
	// per-receipt method information.
	ExternalPayMode string
	// ExternalBankName is the human-readable bank label, populated when the
	// provider exposes it directly. Merit returns this on getpayments;
	// Excellent Books does not.
	ExternalBankName string
}

type PaymentInvoiceLink struct {
	InvoiceID string
	InvoiceNo string
	Amount    decimal.Decimal

	// FromPrepayment is the part of Amount that was moved from a customer
	// prepayment (advance) rather than received as money — a prepayment drawn
	// onto the invoice. Same sign as Amount: negative on a row that frees paid
	// money off the invoice back into a prepayment. Zero when the provider does
	// not distinguish the two, so a caller that needs the split must treat a
	// zero as "unknown", not as "all cash", unless it knows the provider sets it.
	//
	// Set by Excellent Books, where a prepayment application is one receipt with
	// an invoice row and an opposite-signed CUPNr row. Without it a receipt pull
	// cannot tell a credit application from a cash payment on the same invoice,
	// and a caller comparing its own ledger against the provider's attributes a
	// missing cash receipt to a credit application that is already there.
	FromPrepayment decimal.Decimal
}

type Tax struct {
	ID   string
	Code string
	Name string
	Pct  decimal.Decimal
}

// Bank represents a bank account configured in the accounting system. Returned
// by ListBanks. Merit's /getbanks exposes Name, IBAN, BankID; Excellent Books
// has no equivalent register and ListBanks returns nil there.
type Bank struct {
	ID           string
	Name         string
	Description  string
	IBAN         string
	AccountCode  string
	CurrencyCode string
}

type Account struct {
	ID     string
	Code   string
	Name   string
	Active bool
	// Income is set on accounts the program itself files under income. False says
	// nothing: only Business Central's provider reads the category.
	Income bool
}

// PaymentTerm represents a payment-term entry from the accounting system's
// register. For Excellent Books this maps to PDVc rows; Code is what the
// invoice's PayDeal field references. PDType is provider-specific:
// "1"=Regular net-days, "2"=Cash/immediate, "3"=Credit, "4"=Next month.
// Providers without a payment-term register (Merit) return an empty slice.
type PaymentTerm struct {
	Code    string
	Label   string
	PDType  string
	NetDays int
}

type CustomerDebt struct {
	CustomerName string
	CustomerID   string
	DocType      string
	DocDate      time.Time
	DocNo        string
	DueDate      time.Time
	TotalAmount  decimal.Decimal
	PaidAmount   decimal.Decimal
	UnpaidAmount decimal.Decimal
	Currency     string
}

type ItemType string

const (
	ItemTypeStock   ItemType = "stock"
	ItemTypeService ItemType = "service"
	ItemTypeItem    ItemType = "item"
)

type Item struct {
	ID            string          `json:"id"`
	Code          string          `json:"code"`
	Name          string          `json:"name"`
	Description   string          `json:"description"`
	Type          ItemType        `json:"type"`
	UnitOfMeasure string          `json:"unit_of_measure"`
	SalesPrice    decimal.Decimal `json:"sales_price"`
	TaxID         string          `json:"tax_id"`
	// Stock (Merit, Type "stock" items): what the program holds in stock,
	// what is reserved of it, and the current cost of one unit. Zero for every
	// other provider and every non-stock item.
	InventoryQty decimal.Decimal `json:"inventory_qty"`
	ReservedQty  decimal.Decimal `json:"reserved_qty"`
	UnitCost     decimal.Decimal `json:"unit_cost"`
}

type PurchaseInvoice struct {
	ID          string
	Number      string
	VendorName  string
	VendorID    string
	DocDate     time.Time
	DueDate     time.Time
	TotalAmount decimal.Decimal
	TaxAmount   decimal.Decimal
	PaidAmount  decimal.Decimal
	Currency    string
	Paid        bool
	Status      InvoiceStatus
	ReferenceNo string
}

type BatchResult struct {
	Invoice *Invoice
	Err     error
	Index   int
}

// Dimension represents a Merit dimension entry (project, cost center, or department).
type Dimension struct {
	Code    string
	Name    string
	DimID   int    // Merit dimension type ID (from v2/getdimensions)
	ValueID string // Merit dimension value GUID (from v2/getdimensions)
}

// DimensionList holds all available dimension reference data from Merit.
type DimensionList struct {
	Projects    []Dimension
	CostCenters []Dimension
	Departments []Dimension
}
