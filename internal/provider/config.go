package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	defaultOSMgtURL = "https://os-mgt-api.apps.dhbw.cloud"
	defaultDNSURL   = "https://dyndnsapi.dhbw.cloud"

	envCredentialsFile = "DHBW_CLOUD_CREDENTIALS_FILE"
	defaultCredentials = "~/.config/dhbw-cloud/credentials.json"
)

// ProviderModel is the provider block of a configuration; every attribute is optional and falls back to the environment and the credentials file.
type ProviderModel struct {
	OSMgtURL   types.String `tfsdk:"os_mgt_url"`
	OSMgtToken types.String `tfsdk:"os_mgt_token"`
	DNSURL     types.String `tfsdk:"dns_url"`
	DNSToken   types.String `tfsdk:"dns_token"`
}

// ResolvedConfig is what the provider block, the environment and the credentials file add up to; a token stays empty when no source has one. CredentialsFile is the path of the credentials file that was looked at (whether or not it exists), for messages.
type ResolvedConfig struct {
	OSMgtURL, OSMgtToken, DNSURL, DNSToken string
	CredentialsFile                        string
}

type credentialsService struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

type credentialsFile struct {
	OSMgt credentialsService `json:"os_mgt"`
	DNS   credentialsService `json:"dns"`
}

// LoadConfig resolves URLs and tokens per value in the order attribute, environment variable, credentials file (and the default for URLs). A missing credentials file is not an error, an unreadable or malformed one is, and the message names its path.
func LoadConfig(attrs ProviderModel, env func(string) string, readFile func(string) ([]byte, error)) (ResolvedConfig, error) {
	path := credentialsPath(env)
	var file credentialsFile
	data, err := readFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &file); err != nil {
			return ResolvedConfig{}, fmt.Errorf("Die Zugangsdatei %s ist kein gültiges JSON: %w", path, err)
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		return ResolvedConfig{}, fmt.Errorf("Die Zugangsdatei %s kann nicht gelesen werden: %w", path, err)
	}

	pick := func(attr types.String, envName, fromFile, def string) string {
		if v := attr.ValueString(); v != "" {
			return v
		}
		if v := env(envName); v != "" {
			return v
		}
		if fromFile != "" {
			return fromFile
		}
		return def
	}
	return ResolvedConfig{
		OSMgtURL:   pick(attrs.OSMgtURL, "DHBW_CLOUD_OS_MGT_URL", file.OSMgt.URL, defaultOSMgtURL),
		OSMgtToken: pick(attrs.OSMgtToken, "DHBW_CLOUD_OS_MGT_TOKEN", file.OSMgt.Token, ""),
		DNSURL:     pick(attrs.DNSURL, "DHBW_CLOUD_DNS_URL", file.DNS.URL, defaultDNSURL),
		DNSToken:   pick(attrs.DNSToken, "DHBW_CLOUD_DNS_TOKEN", file.DNS.Token, ""),

		CredentialsFile: path,
	}, nil
}

// credentialsPath is the file named by DHBW_CLOUD_CREDENTIALS_FILE or the default location, with a leading ~ resolved to the home directory.
func credentialsPath(env func(string) string) string {
	p := env(envCredentialsFile)
	if p == "" {
		p = defaultCredentials
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home := env("HOME")
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		p = home + p[1:]
	}
	return p
}
