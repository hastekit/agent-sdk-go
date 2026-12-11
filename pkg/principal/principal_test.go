package principal

import "testing"

func TestCloneOwnsItsAttributes(t *testing.T) {
	who := Principal{Tenant: "acme", Attributes: map[string]string{"plan": "pro"}}
	clone := who.Clone()
	clone.Attributes["plan"] = "free"
	if who.Attributes["plan"] != "pro" {
		t.Fatal("clone shares its attributes")
	}
}
