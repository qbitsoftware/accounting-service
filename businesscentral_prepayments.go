package accounting

import (
	"context"
	"fmt"
	"strings"

	"github.com/qbitsoftware/accounting-service/businesscentral"
	"github.com/shopspring/decimal"
)

// Prepayments in Business Central are not a register of their own: an advance is
// a receipt posted without an invoice, which stays open on the customer. A credit
// memo larger than what was owed is open credit in the same way, and both are
// drawn alike.
//
//	PARK  - a payment line with a bank account and no invoice.
//	APPLY - two customer lines under one document number that cancel out: one
//	        takes the amount off the open credit, the other off the invoice. No
//	        money moves.
//	LIST  - the customer's open entries with a negative balance. Business Central
//	        gives the exact amount left.

// CreatePrepayment parks an advance. PrepaymentNo is its document number (at most
// 20 characters), required for the reason a receipt's is.
func (p *businessCentralProvider) CreatePrepayment(ctx context.Context, input CreatePrepaymentInput) (*Prepayment, error) {
	const op = "CreatePrepayment"
	docNo := firstNonEmpty(input.Document, input.PrepaymentNo)
	if err := bcCheckReceipt(docNo, input.BankID, input.Amount); err != nil {
		return nil, p.wrap(op, err)
	}
	if input.CustomerCode == "" {
		return nil, p.wrap(op, fmt.Errorf("%w: the customer is required", ErrInvalidInput))
	}
	e, err := p.bookOnce(ctx, businesscentral.JournalLine{
		CustomerNo: input.CustomerCode, DocumentNo: docNo, DocumentType: businesscentral.DocPayment, Date: input.PaymentDate,
		Description: clip(firstNonEmpty(input.Comment, "Klubio "+docNo), 100), Amount: input.Amount.Neg(), BankAccountNo: input.BankID,
	})
	if err != nil {
		return nil, p.wrap(op, err)
	}
	return bcPrepayment(e), nil
}

func bcPrepayment(e *businesscentral.LedgerEntry) *Prepayment {
	return &Prepayment{
		Number: e.DocumentNo, DocID: e.DocumentNo, CustomerCode: e.CustomerNo, CustomerName: e.CustomerName,
		Amount: e.Amount.Neg(), Remaining: e.RemainingAmount.Neg(), Currency: e.CurrencyCode, Date: parseBCDate(e.PostingDate),
	}
}

// ApplyPrepayment draws Amount from an open credit (PrepaymentNo, its document
// number) onto a posted invoice (InvoiceNo, its GUID). Document is the number of
// the application itself: required, and a repeat with the same one does nothing.
func (p *businessCentralProvider) ApplyPrepayment(ctx context.Context, input ApplyPrepaymentInput) error {
	const op = "ApplyPrepayment"
	bad := func(format string, a ...any) error {
		return p.wrap(op, fmt.Errorf("%w: "+format, append([]any{ErrInvalidInput}, a...)...))
	}
	if err := bcCheckReceipt(input.Document, "-", input.Amount); err != nil {
		return p.wrap(op, err)
	}
	if input.PrepaymentNo == "" || input.InvoiceNo == "" {
		return bad("the prepayment and the invoice are required")
	}
	inv, err := p.client.GetDocument(ctx, businesscentral.Invoices, input.InvoiceNo)
	if err != nil {
		return p.wrap(op, err)
	}
	done, err := p.ledgerByDocument(ctx, inv.CustomerNumber, input.Document)
	if err != nil {
		return p.wrap(op, err)
	}
	if len(done) > 0 {
		return nil
	}
	if inv.RemainingAmount.LessThan(input.Amount) {
		return bad("invoice %s has %s left to pay, less than the %s to apply", inv.Number, inv.RemainingAmount.StringFixed(2), input.Amount.StringFixed(2))
	}
	entries, err := p.ledgerByDocument(ctx, inv.CustomerNumber, input.PrepaymentNo)
	if err != nil {
		return p.wrap(op, err)
	}
	var credit *businesscentral.LedgerEntry
	for i := range entries {
		if entries[i].Open && entries[i].RemainingAmount.IsNegative() {
			credit = &entries[i]
			break
		}
	}
	if credit == nil {
		return p.wrap(op, fmt.Errorf("%w: customer %s has no open credit %s", ErrNotFound, inv.CustomerNumber, input.PrepaymentNo))
	}
	if left := credit.RemainingAmount.Neg(); left.LessThan(input.Amount) {
		return bad("credit %s has %s left, less than the %s to apply", input.PrepaymentNo, left.StringFixed(2), input.Amount.StringFixed(2))
	}
	// Nothing is applied before either side was posted.
	date := input.PaymentDate
	for _, d := range []string{inv.PostingDate, credit.PostingDate} {
		if t := parseBCDate(d); t.After(date) {
			date = t
		}
	}
	desc := clip("Klubio "+firstNonEmpty(inv.ExternalDocumentNumber, inv.Number), 100)
	line := func(amount decimal.Decimal, docType, docNo string) businesscentral.JournalLine {
		return businesscentral.JournalLine{
			CustomerNo: inv.CustomerNumber, DocumentNo: input.Document, Date: date, Description: desc,
			Amount: amount, AppliesToType: docType, AppliesToNo: docNo,
		}
	}
	return p.wrap(op, p.client.PostJournal(ctx, []businesscentral.JournalLine{
		line(input.Amount, credit.DocumentType, credit.DocumentNo),
		line(input.Amount.Neg(), businesscentral.DocInvoice, inv.Number),
	}))
}

// UnallocateToPrepayment is not needed: Business Central credits a paid invoice
// without freeing its payment first, and the credit memo itself becomes the
// customer's open credit.
func (p *businessCentralProvider) UnallocateToPrepayment(_ context.Context, _ UnallocateToPrepaymentInput) (*Prepayment, error) {
	return nil, p.unsupported("UnallocateToPrepayment", "a paid invoice can be credited as it is")
}

// ListPrepayments answers the open credit, oldest first, with what is left of
// each. The dates bound the day the credit arose.
func (p *businessCentralProvider) ListPrepayments(ctx context.Context, input ListPrepaymentsInput) ([]Prepayment, error) {
	conds := []string{"Open eq true"}
	if c := strings.TrimSpace(input.CustomerCode); c != "" {
		conds = append(conds, "Customer_No eq "+businesscentral.Quote(c))
	}
	if !input.Since.IsZero() {
		conds = append(conds, "Posting_Date ge "+bcDate(input.Since))
	}
	if !input.Until.IsZero() {
		conds = append(conds, "Posting_Date le "+bcDate(input.Until))
	}
	rows, err := p.client.Ledger(ctx, conds...)
	if err != nil {
		return nil, p.wrap("ListPrepayments", err)
	}
	out := []Prepayment{}
	for i := range rows {
		if rows[i].RemainingAmount.IsNegative() {
			out = append(out, *bcPrepayment(&rows[i]))
		}
	}
	return out, nil
}
