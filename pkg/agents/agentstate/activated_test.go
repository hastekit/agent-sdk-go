package agentstate

import (
	"slices"
	"testing"
)

func TestActivateDeferredToolsKeepsOrderWithoutDuplicates(t *testing.T) {
	s := NewRunState()
	s.ActivateDeferredTools("get_user", "")
	s.ActivateDeferredTools("send_email", "get_user")
	if !slices.Equal(s.ActivatedDeferredTools, []string{"get_user", "send_email"}) {
		t.Fatalf("activated = %v", s.ActivatedDeferredTools)
	}
	clone := s.Clone()
	clone.ActivateDeferredTools("delete_account")
	if len(s.ActivatedDeferredTools) != 2 {
		t.Fatal("a clone shares the run's state")
	}
}
