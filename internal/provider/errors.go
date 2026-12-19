package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

// apiErrorBody is the JSON both APIs answer errors with: readable text in error and a stable reason in code. Older answers carry message instead of error.
type apiErrorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Code    string `json:"code"`
}

func (b apiErrorBody) text() string {
	if b.Error != "" {
		return b.Error
	}
	return b.Message
}

// APIError turns a failed API answer into an error diagnostic. A 403 from a read-only token (code read_only, which both APIs answer with for writes) gets its own message, since that is the one a user can act on.
func APIError(service string, status int, body []byte) diag.Diagnostic {
	var b apiErrorBody
	_ = json.Unmarshal(body, &b)
	text := b.text()
	if text == "" && !json.Valid(body) {
		text = truncateBody(strings.TrimSpace(string(body)))
	}

	switch {
	case status == http.StatusUnauthorized:
		return diag.NewErrorDiagnostic("Token invalid or expired", fmt.Sprintf("The %s service rejected the API token. Create a new token in the portal and set it as an attribute, an environment variable or in the credentials file.", service))
	case status == http.StatusForbidden && isReadOnly(b, body):
		return diag.NewErrorDiagnostic("API token is read-only", fmt.Sprintf("The %s service rejects changes made with a read-only token. Create a token with write access in the portal.", service))
	case status == http.StatusForbidden:
		return diag.NewErrorDiagnostic("Access denied", detail(service, status, text))
	case status == http.StatusNotFound:
		return diag.NewErrorDiagnostic("Not found", detail(service, status, text))
	case status == http.StatusConflict:
		return diag.NewErrorDiagnostic("Conflict", detail(service, status, text))
	default:
		return diag.NewErrorDiagnostic(fmt.Sprintf("Error from %s (HTTP %d)", service, status), detail(service, status, text))
	}
}

func isReadOnly(b apiErrorBody, body []byte) bool {
	if b.Code == "read_only" {
		return true
	}
	s := strings.ToLower(string(body))
	return strings.Contains(s, "read-only") || strings.Contains(s, "read_only")
}

func detail(service string, status int, text string) string {
	if text == "" {
		return fmt.Sprintf("The %s service answered with HTTP %d.", service, status)
	}
	return text
}

// maxBodyInDiagnostic bounds how much of an answer that is not the APIs' JSON (say the HTML page of a proxy's 502) goes into a diagnostic.
const maxBodyInDiagnostic = 300

// truncateBody shortens text to maxBodyInDiagnostic characters (runes, so no character is cut in half) and marks the cut.
func truncateBody(text string) string {
	r := []rune(text)
	if len(r) <= maxBodyInDiagnostic {
		return text
	}
	return string(r[:maxBodyInDiagnostic]) + " … (truncated)"
}
