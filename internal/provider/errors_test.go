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
		{"401", 401, `{"error":"API token invalid, expired or deleted.","code":"unauthenticated"}`, "Token invalid or expired", "os-mgt"},
		{"403 read-only code", 403, `{"error":"This API token is read-only.","code":"read_only"}`, "API token is read-only", "os-mgt"},
		{"403 read-only text", 403, `read-only token`, "API token is read-only", ""},
		{"403 other", 403, `{"error":"No permission.","code":"forbidden"}`, "Access denied", "No permission."},
		{"409 error field", 409, `{"error":"The name is already taken.","code":"conflict"}`, "Conflict", "The name is already taken."},
		{"409 message field", 409, `{"message":"Schon da."}`, "Conflict", "Schon da."},
		{"404", 404, ``, "Not found", ""},
		{"500", 500, `{"error":"Internal error.","code":"internal"}`, "Error from os-mgt", "Internal error."},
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

func TestAPIErrorTruncatesALongNonJSONBody(t *testing.T) {
	page := "<html><body>" + strings.Repeat("Bad Gateway x ", 200) + "</body></html>"
	d := APIError("DNS", 502, []byte(page))
	if n := len([]rune(d.Detail())); n > maxBodyInDiagnostic+20 {
		t.Errorf("detail has %d characters, want about %d", n, maxBodyInDiagnostic)
	}
	if !strings.HasPrefix(d.Detail(), "<html><body>Bad Gateway") || !strings.Contains(d.Detail(), "truncated") {
		t.Errorf("detail = %q", d.Detail())
	}
	if short := APIError("DNS", 502, []byte("Bad Gateway")); short.Detail() != "Bad Gateway" {
		t.Errorf("a short body must stay whole: %q", short.Detail())
	}
}
