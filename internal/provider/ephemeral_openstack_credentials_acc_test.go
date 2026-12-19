package provider

import (
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/echoprovider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
)

// TestAccOpenStackCredentialsEphemeral runs against a real DHBW Cloud instance: set TF_ACC=1, DHBW_CLOUD_OS_MGT_URL, DHBW_CLOUD_OS_MGT_TOKEN and DHBW_CLOUD_TEST_PROJECT_ID (an active project of the token's owner). Ephemeral resources need OpenTofu 1.11 or Terraform 1.10; the test finds the binary through TF_ACC_TERRAFORM_PATH or PATH.
func TestAccOpenStackCredentialsEphemeral(t *testing.T) {
	for _, v := range []string{"DHBW_CLOUD_OS_MGT_URL", "DHBW_CLOUD_OS_MGT_TOKEN", "DHBW_CLOUD_TEST_PROJECT_ID"} {
		if os.Getenv(v) == "" {
			t.Skipf("%s is not set", v)
		}
	}
	resource.Test(t, resource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_10_0)},
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"dhbwcloud": providerserver.NewProtocol6WithError(New("test")()),
			"echo":      echoprovider.NewProviderServer(),
		},
		Steps: []resource.TestStep{{
			Config: `
ephemeral "dhbwcloud_openstack_credentials" "p" {
  project_id = "` + os.Getenv("DHBW_CLOUD_TEST_PROJECT_ID") + `"
  ttl_hours  = 1
}

provider "echo" {
  data = ephemeral.dhbwcloud_openstack_credentials.p
}

resource "echo" "creds" {}
`,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue("echo.creds", tfjsonpath.New("data").AtMapKey("application_credential_id"), knownvalue.NotNull()),
				statecheck.ExpectKnownValue("echo.creds", tfjsonpath.New("data").AtMapKey("region"), knownvalue.NotNull()),
			},
		}},
	})
}
