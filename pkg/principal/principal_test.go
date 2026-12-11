package principal

import "testing"

func TestCloneSharesNothing(t *testing.T) {
	who := Principal{"tenant": "acme", "plan": "pro"}
	clone := who.Clone()
	clone["plan"] = "free"
	if who["plan"] != "pro" {
		t.Fatal("clone shares its facts")
	}
}

func TestIsZero(t *testing.T) {
	if !Principal(nil).IsZero() || !(Principal{}).IsZero() || (Principal{"tenant": "acme"}).IsZero() {
		t.Fatal("only a principal with no facts names nobody")
	}
}
