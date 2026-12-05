package session

import (
	"testing"

	"vdsbridge/internal/proto"
)

func TestUserMatches(t *testing.T) {
	cases := []struct {
		session, want string
		ok            bool
	}{
		{`VDS01\VdsClaude`, "VdsClaude", true},
		{`VDS01\vdsclaude`, "VdsClaude", true}, // case does not matter
		{`VDS01\VdsClaude`, `.\VdsClaude`, true},
		{`VDS01\VdsClaude`, `VDS01\VdsClaude`, true},
		{`VDS01\VdsClaude`, `OTHER\VdsClaude`, false},
		{`VDS01\Administrator`, "VdsClaude", false},
		{`VDS01\VdsClaude2`, "VdsClaude", false}, // no prefix matching
		{"", "VdsClaude", false},                 // session without a user (listener, services)
		{`VDS01\Administrator`, "", true},        // no dedicated account: everyone matches
		{`VDS01\Administrator`, "  ", true},
	}
	for _, c := range cases {
		if got := UserMatches(c.session, c.want); got != c.ok {
			t.Errorf("UserMatches(%q,%q)=%v, want %v", c.session, c.want, got, c.ok)
		}
	}
}

// The point of the dedicated account: the user's own session is never picked, however good it
// looks (active, on the console), as long as the agent account has any session at all.
func TestAgentUserIgnoresOtherSessions(t *testing.T) {
	list := []proto.SessionEntry{
		{ID: 1, State: "active", User: `H\Alp`, Station: "Console"},
		{ID: 3, State: "disconnected", User: `H\VdsClaude`},
		{ID: 65536, State: "listen"},
	}
	mine := FilterUser(list, "VdsClaude")
	if len(mine) != 1 || mine[0].ID != 3 {
		t.Fatalf("filter kept %v", mine)
	}
	s, ok := PickSession(mine, 0, 1)
	if !ok || s.ID != 3 {
		t.Fatalf("picked %v ok=%v, want session 3", s, ok)
	}
	// without the agent account's session there is nothing to serve, not a fallback to the user's
	if _, ok := PickSession(FilterUser(list[:1], "VdsClaude"), 0, 1); ok {
		t.Fatal("the user's own session must never be used in dedicated mode")
	}
	if got := FilterUser(list, ""); len(got) != len(list) {
		t.Fatal("an empty agent user keeps the old behaviour")
	}
}

// The manager reads the account from the live configuration on every look.
func TestManagerReadsAgentUser(t *testing.T) {
	m := NewManager(t.TempDir(), "x.exe", nil)
	if m.agentUser() != "" {
		t.Fatal("no dedicated account by default")
	}
	user := " VdsClaude "
	m.AgentUser = func() string { return user }
	if m.agentUser() != "VdsClaude" {
		t.Fatalf("got %q", m.agentUser())
	}
	user = ""
	if m.agentUser() != "" {
		t.Fatal("clearing the setting must switch back to the shared session")
	}
}
