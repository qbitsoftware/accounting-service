package accounting

import (
	"context"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

// A company can require a VAT code on every prepayment row (JJ-Street,
// 01.12.2026: "field VATCode: Ei tohi olla tühi" on a freeing receipt). The
// code goes on the CUPNr row only, never on the invoice row, and only when
// the caller sets it: an empty VATCode sends exactly the request sent before.
func TestExcellentBooksPrepaymentVATCode(t *testing.T) {
	p, f := newEBFake(t, func(n int, w ebWire) (int, string) {
		if w.Method == "GET" {
			return 200, `{"data":{"@register":"IPVc","IPVc":[
				{"SerNr":"1978","TransDate":"2026-09-10","OKFlag":"1","PayCurCode":"EUR","rows":[
					{"stp":"1","CustCode":"K1","CUPNr":"56","RecVal":"100","VATCode":"4"}]},
				{"SerNr":"1990","TransDate":"2026-09-20","OKFlag":"1","rows":[
					{"stp":"1","CustCode":"K1","InvoiceNr":"221969","RecVal":"30"},
					{"stp":"1","CustCode":"K1","CUPNr":"56","RecVal":"-30","VATCode":"4"}]}]}}`
		}
		return 200, ebCreated("300001")
	})
	ctx := context.Background()
	day := ebDay(2026, 12, 1)
	amt := decimal.RequireFromString("45")

	if _, err := p.UnallocateToPrepayment(ctx, UnallocateToPrepaymentInput{CustomerCode: "K1", InvoiceNo: "S1",
		PrepaymentNo: "100000", Amount: amt, PaymentDate: day, BankID: "P4", VATCode: "4"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ApplyPrepaymentReceipt(ctx, ApplyPrepaymentInput{CustomerCode: "K1", InvoiceNo: "S2",
		PrepaymentNo: "100000", Amount: amt, PaymentDate: day, BankID: "P4", VATCode: "4"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreatePrepayment(ctx, CreatePrepaymentInput{CustomerCode: "K1", PrepaymentNo: "100001",
		Amount: amt, PaymentDate: day, BankID: "P4", VATCode: "4"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ApplyPrepaymentReceipt(ctx, ApplyPrepaymentInput{CustomerCode: "K1", InvoiceNo: "S2",
		PrepaymentNo: "100000", Amount: amt, PaymentDate: day, BankID: "P4"}); err != nil {
		t.Fatal(err)
	}
	pps, err := p.ListPrepayments(ctx, ListPrepaymentsInput{})
	if err != nil {
		t.Fatal(err)
	}

	w := f.wire()
	if !strings.Contains(w[0].Body, "set_row_field.1.VATCode=4") || strings.Contains(w[0].Body, "set_row_field.0.VATCode") {
		t.Errorf("free: VAT code on the prepayment row (1) only: %s", w[0])
	}
	if !strings.Contains(w[1].Body, "set_row_field.1.VATCode=4") || strings.Contains(w[1].Body, "set_row_field.0.VATCode") {
		t.Errorf("apply: VAT code on the prepayment row (1) only: %s", w[1])
	}
	if !strings.Contains(w[2].Body, "set_row_field.0.VATCode=4") {
		t.Errorf("park: VAT code on its one row: %s", w[2])
	}
	if strings.Contains(w[3].Body, "VATCode") {
		t.Errorf("no VAT code set, none sent: %s", w[3])
	}
	if len(pps) != 1 || pps[0].Number != "56" || pps[0].VATCode != "4" || pps[0].Remaining.String() != "70" {
		t.Fatalf("prepayments = %+v, want 56 with 70 left, booked with VAT code 4", pps)
	}
}

// The VAT amount goes on the prepayment row beside the code, only when set:
// JJ-Street's Excellent Books refused a draw without it ("field VATVal: Ei
// tohi olla tühi"), at 0% the amount is 0.
func TestExcellentBooksPrepaymentVATAmount(t *testing.T) {
	p, f := newEBFake(t, func(n int, w ebWire) (int, string) { return 200, ebCreated("300002") })
	ctx := context.Background()
	day := ebDay(2026, 12, 1)
	amt := decimal.RequireFromString("45")
	zero := decimal.Zero
	if _, err := p.ApplyPrepaymentReceipt(ctx, ApplyPrepaymentInput{CustomerCode: "K1", InvoiceNo: "S2",
		PrepaymentNo: "100000", Amount: amt, PaymentDate: day, BankID: "P4", VATCode: "2", VATAmount: &zero}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UnallocateToPrepayment(ctx, UnallocateToPrepaymentInput{CustomerCode: "K1", InvoiceNo: "S1",
		PrepaymentNo: "100001", Amount: amt, PaymentDate: day, BankID: "P4", VATCode: "2", VATAmount: &zero}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreatePrepayment(ctx, CreatePrepaymentInput{CustomerCode: "K1", PrepaymentNo: "100002",
		Amount: amt, PaymentDate: day, BankID: "P4", VATCode: "2", VATAmount: &zero}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ApplyPrepaymentReceipt(ctx, ApplyPrepaymentInput{CustomerCode: "K1", InvoiceNo: "S2",
		PrepaymentNo: "100000", Amount: amt, PaymentDate: day, BankID: "P4", VATCode: "2"}); err != nil {
		t.Fatal(err)
	}
	w := f.wire()
	for i, row := range []string{"1", "1", "0"} {
		if !strings.Contains(w[i].Body, "set_row_field."+row+".VATVal=0") {
			t.Errorf("request %d: VAT amount on row %s: %s", i, row, w[i])
		}
	}
	if strings.Contains(w[0].Body, "set_row_field.0.VATVal") {
		t.Errorf("apply: no VAT amount on the invoice row: %s", w[0])
	}
	if strings.Contains(w[3].Body, "VATVal") {
		t.Errorf("no VAT amount set, none sent: %s", w[3])
	}
}
