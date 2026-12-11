package principal

import (
	"context"
	"testing"
)

func TestContextCarriesThePrincipal(t *testing.T) {
	if _, ok := FromContext(context.Background()); ok {
		t.Fatal("a bare context names somebody")
	}
	if _, ok := FromContext(NewContext(context.Background(), Principal{})); ok {
		t.Fatal("the zero principal names somebody")
	}
	who := Principal{Tenant: "acme", Subject: "ada@acme.io", Attributes: map[string]string{"plan": "pro"}}
	got, ok := FromContext(NewContext(context.Background(), who))
	if !ok || got.Tenant != "acme" || got.Subject != "ada@acme.io" || got.Attributes["plan"] != "pro" {
		t.Fatalf("got %+v, %v", got, ok)
	}
}

func TestCloneOwnsItsAttributes(t *testing.T) {
	who := Principal{Tenant: "acme", Attributes: map[string]string{"plan": "pro"}}
	clone := who.Clone()
	clone.Attributes["plan"] = "free"
	if who.Attributes["plan"] != "pro" {
		t.Fatal("clone shares its attributes")
	}
}
