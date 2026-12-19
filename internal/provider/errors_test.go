package provider

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

func TestAPIError(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		summary string
		detail  string
	}{
		{"401", 401, `{"error":"API-Token ungültig, abgelaufen oder gelöscht.","code":"unauthenticated"}`, "Token ungültig oder abgelaufen", "os-mgt"},
		{"403 read-only code", 403, `{"error":"Dieses API-Token darf nur lesen.","code":"read_only"}`, "API-Token ist nur lesend", "os-mgt"},
		{"403 read-only text", 403, `read-only token`, "API-Token ist nur lesend", ""},
		{"403 other", 403, `{"error":"Keine Berechtigung.","code":"forbidden"}`, "Zugriff verweigert", "Keine Berechtigung."},
		{"409 error field", 409, `{"error":"Der Name ist schon vergeben.","code":"conflict"}`, "Konflikt", "Der Name ist schon vergeben."},
		{"409 message field", 409, `{"message":"Schon da."}`, "Konflikt", "Schon da."},
		{"404", 404, ``, "Nicht gefunden", ""},
		{"500", 500, `{"error":"Interner Fehler.","code":"internal"}`, "Fehler von os-mgt", "Interner Fehler."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := APIError("os-mgt", tc.status, []byte(tc.body))
			if d.Severity() != diag.SeverityError {
				t.Fatalf("severity %v", d.Severity())
			}
			if !strings.Contains(d.Summary(), tc.summary) {
				t.Errorf("summary %q lacks %q", d.Summary(), tc.summary)
			}
			if !strings.Contains(d.Detail(), tc.detail) {
				t.Errorf("detail %q lacks %q", d.Detail(), tc.detail)
			}
		})
	}
}
