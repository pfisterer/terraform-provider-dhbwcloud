# terraform-provider-dhbwcloud

OpenTofu/Terraform provider for the DHBW Cloud self-service: OpenStack credentials, projects and DNS (zones and records). Provider address: `registry.opentofu.org/pfisterer/dhbwcloud`, resource types prefixed with `dhbwcloud_`.

Minimum versions: OpenTofu 1.11 or Terraform 1.10 (the provider uses ephemeral resources, protocol 6).

## Configuration

Each value is looked up in this order: attribute in the `provider` block, environment variable, credentials file.

| Attribute | Environment variable | Default |
| --- | --- | --- |
| `os_mgt_url` | `DHBW_CLOUD_OS_MGT_URL` | `https://os-mgt-api.apps.dhbw.cloud` |
| `os_mgt_token` (sensitive) | `DHBW_CLOUD_OS_MGT_TOKEN` | |
| `dns_url` | `DHBW_CLOUD_DNS_URL` | `https://dyndnsapi.dhbw.cloud` |
| `dns_token` (sensitive) | `DHBW_CLOUD_DNS_TOKEN` | |

The credentials file is `~/.config/dhbw-cloud/credentials.json` or the file named by `DHBW_CLOUD_CREDENTIALS_FILE`:

```json
{"os_mgt": {"url": "https://os-mgt-api.apps.dhbw.cloud", "token": "os_mgt_..."}, "dns": {"url": "https://dyndnsapi.dhbw.cloud", "token": "dynz_token_..."}}
```

A missing file is not an error; a missing token only matters once a resource of the respective service is used.

```hcl
terraform {
  required_providers {
    dhbwcloud = {
      source = "pfisterer/dhbwcloud"
    }
  }
}

provider "dhbwcloud" {}
```

## OpenStack credentials (ephemeral)

`dhbwcloud_openstack_credentials` creates a short-lived application credential for a project at the start of a run and deletes it at the end; it ends up in neither state nor plan and does not appear in the project history (otherwise every `plan` and `apply` would write two entries). The values are meant for the `provider "openstack"` block (see `examples/ephemeral-resources/`). This requires the administration of the DHBW Cloud instance to have enabled OpenStack credentials (os-mgt with `OPENSTACK_TWINS_ENABLED`); otherwise opening fails with an understandable message.

Projects (`dhbwcloud_project`) and the infrastructure in them belong in separate stacks: the credentials only exist once the project has been approved and set up in OpenStack, and the openstack provider needs them already when planning.

If a run fails (for example a failed `tofu apply`), OpenTofu does not call the delete at the end. The credentials then stay valid until they expire (`ttl_hours`, default 2 hours). During the next run the provider deletes expired credentials of its own whose name begins with the configured `name` and the server's suffix ` #`; credentials that are still valid are left untouched so that parallel runs do not disturb each other. A short `ttl_hours` keeps the window small.

## Examples

`examples/full/` contains two separate stacks: `projects/` requests a project with `dhbwcloud_project`, `infra/` fetches ephemeral OpenStack credentials and uses them to create an `openstack_compute_instance_v2`. The reference for each resource is under `docs/`.

## Development

```sh
make build          # builds the provider
make test           # unit tests
make testacc        # acceptance tests (TF_ACC=1)
make install-local  # go install, the binary ends up in ~/go/bin
make docs           # regenerates docs/ (tfplugindocs from templates/ and examples/); CI checks that there is no diff
```

To try the provider without the registry, add a `dev_overrides` block to `~/.tofurc` (or `~/.terraformrc`) that points to the directory with the built binary (`go env GOBIN`, otherwise `~/go/bin`):

```hcl
provider_installation {
  dev_overrides {
    "registry.opentofu.org/pfisterer/dhbwcloud" = "/Users/<name>/go/bin"
  }
  direct {}
}
```

With `dev_overrides`, `tofu init` is not needed for this provider; OpenTofu then warns that overrides are active.

## Release

A tag `v*` starts `.github/workflows/release.yml`: goreleaser builds linux/darwin/windows for amd64 and arm64, creates `SHA256SUMS` and signs it with GPG (secrets `GPG_PRIVATE_KEY` and `PASSPHRASE`). The public key is registered with the registry.

## License

MPL-2.0, see `LICENSE`.
