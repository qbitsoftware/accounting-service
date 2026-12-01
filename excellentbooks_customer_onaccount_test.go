package accounting

import (
	"context"
	"strings"
	"testing"
)

// OnAccount ("prepayments allowed") on an Excellent Books customer card: sent
// only when the caller sets it, as "1"/"0", on create and on update; read
// back as false when Excellent Books leaves the field out, which it does for 0
// (observed on the test company 01.12.2026: GET CUVc/<code> carries no
// OnAccount for a card with it off).
func TestExcellentBooksCustomerOnAccount(t *testing.T) {
	on, off := true, false
	p, f := newEBFake(t, func(n int, w ebWire) (int, string) {
		switch {
		case w.Method == "POST":
			return 200, `{"data":{"@register":"CUVc","CUVc":[{"Code":"K1","Name":"A","OnAccount":"1"}]}}`
		case w.Method == "GET" && strings.HasSuffix(w.Path, "/K2"):
			return 200, `{"data":{"@register":"CUVc","CUVc":[{"Code":"K2","Name":"B"}]}}`
		case w.Method == "GET":
			return 200, `{"data":{"@register":"CUVc","CUVc":[{"Code":"K1","Name":"A","OnAccount":"1"}]}}`
		}
		return 200, `{"data":{"@register":"CUVc","CUVc":[]}}`
	})
	ctx := context.Background()

	created, err := p.CreateCustomer(ctx, CreateCustomerInput{Code: "K1", Name: "A", OnAccount: &on})
	if err != nil {
		t.Fatal(err)
	}
	if created.OnAccount == nil || !*created.OnAccount {
		t.Fatalf("created OnAccount = %v, want true", created.OnAccount)
	}
	if _, err := p.CreateCustomer(ctx, CreateCustomerInput{Code: "K3", Name: "C"}); err != nil {
		t.Fatal(err)
	}
	if err := p.UpdateCustomer(ctx, UpdateCustomerInput{ID: "K2", OnAccount: &on}); err != nil {
		t.Fatal(err)
	}
	if err := p.UpdateCustomer(ctx, UpdateCustomerInput{ID: "K1", OnAccount: &off}); err != nil {
		t.Fatal(err)
	}
	k2, err := p.GetCustomer(ctx, "K2")
	if err != nil {
		t.Fatal(err)
	}
	if k2.OnAccount == nil || *k2.OnAccount {
		t.Fatalf("K2 OnAccount = %v, want false (field absent)", k2.OnAccount)
	}

	w := f.wire()
	if len(w) != 5 {
		t.Fatalf("requests = %v", w)
	}
	if !strings.Contains(w[0].Body, "set_field.OnAccount=1") {
		t.Errorf("create with OnAccount: %s", w[0])
	}
	if strings.Contains(w[1].Body, "OnAccount") {
		t.Errorf("create without OnAccount must leave the company default: %s", w[1])
	}
	if w[2].Method != "PATCH" || w[2].Path != "CUVc/K2" || !strings.Contains(w[2].Body, "set_field.OnAccount=1") {
		t.Errorf("update on: %s", w[2])
	}
	if !strings.Contains(w[3].Body, "set_field.OnAccount=0") {
		t.Errorf("update off: %s", w[3])
	}
}
