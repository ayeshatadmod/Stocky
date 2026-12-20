package ledger

import (
	"testing"

	"github.com/shopspring/decimal"
)

// d is a tiny helper so the tests read nicely: d("10.5") is the decimal 10.5.
func d(s string) decimal.Decimal {
	x, _ := decimal.NewFromString(s)
	return x
}

var model = FeeModel{BrokeragePct: d("0.03"), STTPct: d("0.10"), ExchangePct: d("0.00345"), GSTPct: d("18")}

func TestFeesAreComputedAndRounded(t *testing.T) {
	f := model.Compute(d("29000"))
	// brokerage 8.7, stt 29, exchange 1.0005, and GST 18% of (8.7 + 1.0005) = 1.7461
	if !f.Brokerage.Equal(d("8.7")) || !f.STT.Equal(d("29")) || !f.Exchange.Equal(d("1.0005")) || !f.GST.Equal(d("1.7461")) {
		t.Fatalf("unexpected fees: %+v", f)
	}
	if !f.Total().Equal(d("40.4466")) {
		t.Fatalf("unexpected total %s", f.Total())
	}
}

func TestRewardEntryBalances(t *testing.T) {
	gross := d("30450")
	lines := RewardLines("u1", "RELIANCE", d("10.5"), gross, model.Compute(gross))
	if err := Validate(lines); err != nil {
		t.Fatal(err)
	}
}

func TestRefundAndCorporateEntriesBalance(t *testing.T) {
	if err := Validate(AdjustmentLines("u1", "TCS", d("2"), d("8200"))); err != nil {
		t.Fatal(err)
	}
	for _, delta := range []string{"5.25", "-3.333333"} {
		if err := Validate(CorporateLines("u1", "INFY", d(delta))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnbalancedEntryIsRejected(t *testing.T) {
	lines := []Line{
		stockLine("A", Debit, "TCS", d("1")),
		stockLine("B", Credit, "TCS", d("0.999999")),
	}
	if Validate(lines) == nil {
		t.Fatal("expected an error for an entry that doesn't balance")
	}
}

func TestBankersRounding(t *testing.T) {
	// an exact tie goes to the even digit
	if got := Round4(d("0.00005")); !got.Equal(d("0")) {
		t.Fatalf("got %s", got)
	}
	if got := Round4(d("0.00015")); !got.Equal(d("0.0002")) {
		t.Fatalf("got %s", got)
	}
}
