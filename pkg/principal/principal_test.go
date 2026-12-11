package principal

import "testing"

func TestCloneOwnsItsAttributes(t *testing.T) {
	who := Principal{ID: "ada", Attributes: map[string]string{"plan": "pro"}}
	clone := who.Clone()
	clone.Attributes["plan"] = "free"
	if who.Attributes["plan"] != "pro" {
		t.Fatal("clone shares its attributes")
	}
}

func TestIsZero(t *testing.T) {
	if !(Principal{}).IsZero() || (Principal{ID: "ada"}).IsZero() || (Principal{Namespace: "acme"}).IsZero() || (Principal{Attributes: map[string]string{"plan": "pro"}}).IsZero() {
		t.Fatal("only a principal with nothing set names nobody")
	}
}
