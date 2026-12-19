package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestProviderServesProtocol6WithSensitiveTokens(t *testing.T) {
	srv, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.GetProviderSchema(context.Background(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		t.Errorf("diagnostic: %s %s", d.Summary, d.Detail)
	}
	attrs := map[string]*tfprotov6.SchemaAttribute{}
	for _, a := range resp.Provider.Block.Attributes {
		attrs[a.Name] = a
	}
	for _, n := range []string{"os_mgt_url", "os_mgt_token", "dns_url", "dns_token"} {
		a, ok := attrs[n]
		if !ok {
			t.Fatalf("attribute %s missing", n)
		}
		if !a.Optional {
			t.Errorf("%s not optional", n)
		}
		if got, want := a.Sensitive, n == "os_mgt_token" || n == "dns_token"; got != want {
			t.Errorf("%s sensitive = %v", n, got)
		}
	}
}

func TestProviderConfigureWithoutTokensSucceeds(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DHBW_CLOUD_CREDENTIALS_FILE", "")
	srv, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	schema, _ := srv.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	cfg, err := tfprotov6.NewDynamicValue(schema.Provider.ValueType(), emptyProviderConfig(schema.Provider))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: &cfg})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		t.Errorf("diagnostic: %s %s", d.Summary, d.Detail)
	}
}

// emptyProviderConfig is a provider block with every attribute null, as for a provider "dhbwcloud" {} block.
func emptyProviderConfig(s *tfprotov6.Schema) tftypes.Value {
	typ := s.ValueType()
	vals := map[string]tftypes.Value{}
	for name, at := range typ.(tftypes.Object).AttributeTypes {
		vals[name] = tftypes.NewValue(at, nil)
	}
	return tftypes.NewValue(typ, vals)
}
