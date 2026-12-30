package accounting

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The live test runs the adapter against a real Business Central company:
//
//	BC_LIVE=1 BC_TENANT_ID=… BC_CLIENT_ID=… BC_CLIENT_SECRET=… BC_COMPANY=… \
//	BC_TEMPLATE=10000 BC_ITEM=SER101 BC_TAX=VAT19 BC_TAX_PCT=19 BC_BANK=GIRO BC_ACCOUNT=… \
//	go test -run TestBusinessCentralLive -v .
//
// It POSTS invoices and receipts that cannot be removed. Trial company only.
func bcLive(t *testing.T) (*Client, context.Context) {
	t.Helper()
	if os.Getenv("BC_LIVE") == "" {
		t.Skip("BC_LIVE is not set")
	}
	c, err := NewClient(Config{Provider: "businesscentral", APIID: os.Getenv("BC_CLIENT_ID"), APIKey: os.Getenv("BC_CLIENT_SECRET"), Extra: map[string]string{
		BCExtraTenantID: os.Getenv("BC_TENANT_ID"), BCExtraEnvironment: os.Getenv("BC_ENVIRONMENT"),
		BCExtraCompany: os.Getenv("BC_COMPANY"), BCExtraTemplateCustomer: os.Getenv("BC_TEMPLATE"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	return c, ctx
}

var bcStamp = time.Now().Format("0102150405")

type bcFixture struct {
	*testing.T
	c    *Client
	ctx  context.Context
	cust *Customer
	n    int
}

func bcSetup(t *testing.T, tag string) *bcFixture {
	c, ctx := bcLive(t)
	email := "live" + bcStamp + strings.ToLower(tag) + "@example.com"
	in := CreateCustomerInput{Name: "Õie Žukova " + tag + bcStamp, Email: email, Phone: "+372 5555 555 (ema)", CountryCode: "EE", Address: "Pärna 1", City: "Tallinn", RegNo: "61501010000"}
	cust, err := c.Customers.FindOrCreate(ctx, email, in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.Customers.FindOrCreate(ctx, strings.ToUpper(email), in)
	if err != nil || again.ID != cust.ID {
		t.Fatalf("second lookup: %v %v, want %s", again, err, cust.ID)
	}
	return &bcFixture{T: t, c: c, ctx: ctx, cust: cust}
}

func (f *bcFixture) line(qty, price string) CreateInvoiceLineInput {
	return CreateInvoiceLineInput{Code: os.Getenv("BC_ITEM"), Description: "Treeningtasu – jõuluõhtu", Quantity: dec(qty), UnitPrice: dec(price), TaxID: os.Getenv("BC_TAX"), TaxRate: dec(os.Getenv("BC_TAX_PCT"))}
}

func (f *bcFixture) input(total string, lines ...CreateInvoiceLineInput) CreateInvoiceInput {
	f.n++
	day := time.Now().Truncate(24 * time.Hour)
	return CreateInvoiceInput{CustomerID: f.cust.ID, DocDate: day, DueDate: day.AddDate(0, 0, 14), InvoiceNo: fmt.Sprintf("LIVE%s%s-%d", bcStamp, f.cust.ID, f.n),
		RefNo: bcStamp + strconv.Itoa(f.n), Currency: "EUR", Lines: lines, TotalWithVAT: dec(total)}
}

func (f *bcFixture) invoice(total string, lines ...CreateInvoiceLineInput) (*Invoice, CreateInvoiceInput) {
	f.Helper()
	in := f.input(total, lines...)
	inv, err := f.c.Invoices.Create(f.ctx, in)
	if err != nil {
		f.Fatalf("create invoice %s: %v", total, err)
	}
	if !inv.TotalAmount.Equal(dec(total)) {
		f.Fatalf("invoice total %s, want %s", inv.TotalAmount, total)
	}
	return inv, in
}

func (f *bcFixture) wantPaid(id, paid string, status InvoiceStatus) {
	f.Helper()
	inv, err := f.c.Invoices.Get(f.ctx, id)
	if err != nil {
		f.Fatal(err)
	}
	if !inv.PaidAmount.Equal(dec(paid)) || inv.Status != status {
		f.Errorf("invoice %s: paid %s (%s), want %s (%s)", inv.Number, inv.PaidAmount, inv.Status, paid, status)
	}
}

func (f *bcFixture) receipt(inv *Invoice, doc, amount string) *CreatedReceipt {
	f.Helper()
	r, err := f.c.Payments.CreateReceipt(f.ctx, CreatePaymentInput{InvoiceNo: inv.ID, CustomerCode: f.cust.ID, Document: doc, Amount: dec(amount), PaymentDate: time.Now(), BankID: os.Getenv("BC_BANK")})
	if err != nil {
		f.Fatalf("receipt %s: %v", doc, err)
	}
	return r
}

func TestBusinessCentralLiveSetup(t *testing.T) {
	c, ctx := bcLive(t)
	if err := c.TestConnection(ctx); err != nil {
		t.Fatal(err)
	}
	tax, err := c.Taxes.List(ctx)
	t.Log("taxes", tax, err)
	banks, err := c.Taxes.ListBanks(ctx)
	t.Log("banks", banks, err)
	acc, err := c.Taxes.ListAccounts(ctx)
	if err != nil || len(acc) == 0 {
		t.Fatal(len(acc), err)
	}
	for _, a := range acc {
		if strings.HasPrefix(a.Code, "8") || strings.HasPrefix(a.Code, "4") {
			t.Log("account", a)
		}
	}
	items, err := c.Items.List(ctx, ListItemsInput{})
	t.Log("items", len(items), err)
	terms, err := c.Taxes.ListPaymentTerms(ctx)
	t.Log("terms", len(terms), err)
}

func TestBusinessCentralLiveInvoices(t *testing.T) {
	t.Parallel()
	f := bcSetup(t, "I")
	inv, in := f.invoice("119.00", f.line("1", "100"))
	if inv.ReferenceNo != in.RefNo || inv.CustomerID != f.cust.ID || inv.DueDate.Format("2006-01-02") != in.DueDate.Format("2006-01-02") {
		t.Errorf("read back %+v", inv)
	}
	again, err := f.c.Invoices.Create(f.ctx, in)
	if err != nil || again.ID != inv.ID {
		t.Errorf("a repeat must answer the same invoice: %v %v", again, err)
	}
	other := in
	other.TotalWithVAT, other.Lines = dec("11.90"), []CreateInvoiceLineInput{f.line("1", "10")}
	if _, err := f.c.Invoices.Create(f.ctx, other); err == nil {
		t.Error("the same number with another amount must be refused")
	}
	byRef, err := f.c.Invoices.FindByRef(f.ctx, in.RefNo)
	if err != nil || byRef.ID != inv.ID {
		t.Errorf("by reference: %v %v", byRef, err)
	}
	// discount as a negative price
	f.invoice("31.54", f.line("1", "40"), f.line("1", "-13.5"))
	// VAT rounded per line (2 x 1.90 = 23.84), where BC says 23.85
	f.invoice("23.84", f.line("1", "10.02"), f.line("1", "10.02"))
	// a wrong total is never posted
	bad := f.input("24.00", f.line("1", "10.02"))
	if _, err := f.c.Invoices.Create(f.ctx, bad); err == nil {
		t.Error("a total that does not match must be refused")
	} else {
		t.Log("refusal reads:", err)
	}
	if acc := os.Getenv("BC_ACCOUNT"); acc != "" {
		l := f.line("1", "100")
		l.Code, l.AccountCode = "", acc
		f.invoice("119.00", l)
	}
	list, err := f.c.Invoices.List(f.ctx, ListInvoicesInput{PeriodStart: time.Now().AddDate(0, 0, -1), PeriodEnd: time.Now(), CustomerCode: f.cust.ID})
	if err != nil || len(list) < 3 {
		t.Errorf("list: %d %v", len(list), err)
	}
	pdf, err := f.c.Invoices.GetPDF(f.ctx, inv.ID, false)
	if err != nil || !strings.HasPrefix(string(pdf.FileContent), "%PDF") {
		t.Errorf("pdf: %v", err)
	}
}

func TestBusinessCentralLiveReceipts(t *testing.T) {
	t.Parallel()
	f := bcSetup(t, "R")
	inv, _ := f.invoice("119.00", f.line("1", "100"))
	doc := "PMT" + bcStamp
	r := f.receipt(inv, doc+"A", "40")
	f.wantPaid(inv.ID, "40", InvoiceStatusPartial)
	if again := f.receipt(inv, doc+"A", "40"); again.ID != r.ID {
		t.Errorf("a repeat booked a second receipt: %s and %s", r.ID, again.ID)
	}
	f.wantPaid(inv.ID, "40", InvoiceStatusPartial)
	// overpaid by 21: the rest stays as credit
	f.receipt(inv, doc+"B", "100")
	f.wantPaid(inv.ID, "119", InvoiceStatusPaid)
	credit, err := f.c.Prepayments.List(f.ctx, ListPrepaymentsInput{CustomerCode: f.cust.ID})
	if err != nil || len(credit) != 1 || !credit[0].Remaining.Equal(dec("21")) {
		t.Fatalf("credit after overpaying: %+v %v", credit, err)
	}
	// two at the same moment on two invoices
	a, _ := f.invoice("119.00", f.line("1", "100"))
	b, _ := f.invoice("59.50", f.line("1", "50"))
	var wg sync.WaitGroup
	for i, x := range []*Invoice{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.c.Payments.CreateReceipt(f.ctx, CreatePaymentInput{InvoiceNo: x.ID, Document: doc + "P" + strconv.Itoa(i), Amount: x.TotalAmount, PaymentDate: time.Now(), BankID: os.Getenv("BC_BANK")}); err != nil {
				t.Errorf("parallel receipt: %v", err)
			}
		}()
	}
	wg.Wait()
	f.wantPaid(a.ID, "119", InvoiceStatusPaid)
	f.wantPaid(b.ID, "59.5", InvoiceStatusPaid)
	ps, err := f.c.Payments.List(f.ctx, ListPaymentsInput{PeriodStart: time.Now().AddDate(0, 0, -1), PeriodEnd: time.Now()})
	n := 0
	for _, p := range ps {
		if p.CounterPartID == f.cust.ID {
			n++
		}
	}
	if err != nil || n != 4 {
		t.Errorf("receipts listed: %d, want 4 (%v)", n, err)
	}
}

func TestBusinessCentralLiveCredits(t *testing.T) {
	t.Parallel()
	f := bcSetup(t, "C")
	memo := func(orig *Invoice, total, net string) *Invoice {
		f.Helper()
		in := f.input("0", f.line("1", net))
		cn, err := f.c.Invoices.CreateCreditNote(f.ctx, CreateCreditNoteInput{CustomerID: f.cust.ID, DocDate: in.DocDate, InvoiceNo: "K" + in.InvoiceNo, Lines: in.Lines,
			TotalAmount: dec(net), TotalWithVAT: dec(total), OriginalInvoiceNo: orig.ID})
		if err != nil {
			f.Fatalf("credit note: %v", err)
		}
		if !cn.TotalAmount.Equal(dec(total)) {
			f.Errorf("credit note total %s, want %s", cn.TotalAmount, total)
		}
		return cn
	}
	open, _ := f.invoice("119.00", f.line("1", "100"))
	memo(open, "-59.50", "-50")
	f.wantPaid(open.ID, "59.5", InvoiceStatusPartial)
	memo(open, "-59.50", "-50")
	f.wantPaid(open.ID, "119", InvoiceStatusPaid)

	paid, _ := f.invoice("119.00", f.line("1", "100"))
	f.receipt(paid, "CRP"+bcStamp, "119")
	cn := memo(paid, "-119.00", "-100")
	credit, err := f.c.Prepayments.List(f.ctx, ListPrepaymentsInput{CustomerCode: f.cust.ID})
	if err != nil || len(credit) != 1 || credit[0].Number != cn.Number || !credit[0].Remaining.Equal(dec("119")) {
		t.Fatalf("credit after crediting a paid invoice: %+v %v", credit, err)
	}
	// that credit pays the next invoice
	next, _ := f.invoice("59.50", f.line("1", "50"))
	apply := ApplyPrepaymentInput{InvoiceNo: next.ID, PrepaymentNo: cn.Number, Amount: dec("59.5"), PaymentDate: time.Now(), Document: "APC" + bcStamp}
	for range 2 {
		if err := f.c.Prepayments.Apply(f.ctx, apply); err != nil {
			t.Fatalf("apply credit: %v", err)
		}
	}
	f.wantPaid(next.ID, "59.5", InvoiceStatusPaid)
	credit, _ = f.c.Prepayments.List(f.ctx, ListPrepaymentsInput{CustomerCode: f.cust.ID})
	if len(credit) != 1 || !credit[0].Remaining.Equal(dec("59.5")) {
		t.Errorf("credit left: %+v", credit)
	}
}

func TestBusinessCentralLivePrepayment(t *testing.T) {
	t.Parallel()
	f := bcSetup(t, "P")
	in := CreatePrepaymentInput{CustomerCode: f.cust.ID, PrepaymentNo: "PARK" + bcStamp, Amount: dec("150"), PaymentDate: time.Now(), BankID: os.Getenv("BC_BANK")}
	pp, err := f.c.Prepayments.Create(f.ctx, in)
	if err != nil || !pp.Remaining.Equal(dec("150")) {
		t.Fatalf("park: %+v %v", pp, err)
	}
	if _, err := f.c.Prepayments.Create(f.ctx, in); err != nil {
		t.Errorf("a repeat: %v", err)
	}
	a, _ := f.invoice("119.00", f.line("1", "100"))
	b, _ := f.invoice("119.00", f.line("1", "100"))
	for i, x := range []struct {
		inv *Invoice
		amt string
	}{{a, "119"}, {b, "31"}} {
		if err := f.c.Prepayments.Apply(f.ctx, ApplyPrepaymentInput{InvoiceNo: x.inv.ID, PrepaymentNo: pp.Number, Amount: dec(x.amt), PaymentDate: time.Now(), Document: fmt.Sprintf("AP%s%d", bcStamp, i)}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		f.wantPaid(x.inv.ID, x.amt, map[string]InvoiceStatus{"119": InvoiceStatusPaid, "31": InvoiceStatusPartial}[x.amt])
	}
	if err := f.c.Prepayments.Apply(f.ctx, ApplyPrepaymentInput{InvoiceNo: b.ID, PrepaymentNo: pp.Number, Amount: dec("1"), PaymentDate: time.Now(), Document: "APX" + bcStamp}); err == nil {
		t.Error("drawing more than is left must be refused")
	}
	left, err := f.c.Prepayments.List(f.ctx, ListPrepaymentsInput{CustomerCode: f.cust.ID})
	if err != nil || len(left) != 0 {
		t.Errorf("nothing should be left: %+v %v", left, err)
	}
}

// A member may pay before the date the invoice carries, and credit may be drawn
// onto an invoice dated ahead.
func TestBusinessCentralLiveEarly(t *testing.T) {
	f := bcSetup(t, "Early")
	in := f.input("119", f.line("1", "100"))
	in.DocDate, in.DueDate = in.DocDate.AddDate(0, 0, 5), in.DueDate.AddDate(0, 0, 5)
	inv, err := f.c.Invoices.Create(f.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	f.receipt(inv, "KLUBIO-PMT-"+bcStamp[4:]+"1", "50")
	f.wantPaid(inv.ID, "50", InvoiceStatusPartial)
	adv := "KLB-PP-" + bcStamp[2:]
	if _, err := f.c.Prepayments.Create(f.ctx, CreatePrepaymentInput{CustomerCode: f.cust.ID, PrepaymentNo: adv, Amount: dec("69"), PaymentDate: time.Now(), BankID: os.Getenv("BC_BANK")}); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Prepayments.Apply(f.ctx, ApplyPrepaymentInput{InvoiceNo: inv.ID, CustomerCode: f.cust.ID, PrepaymentNo: adv, Document: "KLB-A" + bcStamp, Amount: dec("69"), PaymentDate: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f.wantPaid(inv.ID, "119", InvoiceStatusPaid)

	in = f.input("119", f.line("1", "100"))
	in.DocDate, in.DueDate = in.DocDate.AddDate(0, 0, 5), in.DueDate.AddDate(0, 0, 5)
	if inv, err = f.c.Invoices.Create(f.ctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err := f.c.Invoices.CreateCreditNote(f.ctx, CreateCreditNoteInput{CustomerID: f.cust.ID, InvoiceNo: in.InvoiceNo + "K", DocDate: in.DocDate.AddDate(0, 0, -5), Lines: []CreateInvoiceLineInput{f.line("1", "-100")}, TotalWithVAT: dec("-119"), OriginalInvoiceNo: inv.ID}); err != nil {
		t.Fatal(err)
	}
	f.wantPaid(inv.ID, "119", InvoiceStatusPaid)
}
