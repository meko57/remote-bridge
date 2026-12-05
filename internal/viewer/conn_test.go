package viewer

import (
	"strings"
	"testing"

	"vdsbridge/internal/client"
)

func TestConnTextOldAgent(t *testing.T) {
	old := &client.APIError{Status: 404, Msg: "HTTP 404: 404 page not found"}
	if got := connText(old); !strings.Contains(got, "eski") || !strings.Contains(got, "vdsagent install") {
		t.Fatalf("an agent without /v1/activity must be named as outdated, got %q", got)
	}
	if got := connText(&client.APIError{Code: "unreachable", Msg: "x"}); got != "VDS'e bağlanılamıyor" {
		t.Fatalf("unreachable: %q", got)
	}
	if got := connText(&client.APIError{Status: 500, Msg: "boom"}); !strings.Contains(got, "boom") {
		t.Fatalf("other errors keep their message, got %q", got)
	}
}
