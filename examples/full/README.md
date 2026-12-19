# Complete example: project, VM and DNS name

Two separate stacks, because the OpenStack credentials only exist once the project has been approved and set up in OpenStack, and the openstack provider needs them already when planning.

1. `projects/` requests a project from a budget (`dhbwcloud_project`) and outputs `project_id`.
2. `infra/` fetches ephemeral OpenStack credentials for that project, looks up the Ubuntu 24.04 image, creates a key pair, a security group with HTTP/HTTPS rules for IPv6 and a VM on the shared IPv6 network `DHBWV6`, and writes an AAAA record `demo.<your personal zone>` for it.

## Prerequisites

- OpenTofu 1.11 or Terraform 1.10.
- A connection from within the DHBW: campus or lab network, DHBW Wi-Fi or DHBW VPN. The APIs, OpenStack and the VM are not reachable from elsewhere; for SSH to the VM your device also needs IPv6 there.
- The two API tokens in `~/.config/dhbw-cloud/credentials.json` or in environment variables, see the [provider documentation](../../docs/index.md).
- For `infra/`: the operator must have enabled OpenStack credentials for the instance; if not, opening the ephemeral resource fails with a clear message.

## Run

```sh
cd projects
cp terraform.tfvars.example terraform.tfvars   # set budget_id
tofu init
tofu apply
tofu output -raw project_id

cd ../infra
cp terraform.tfvars.example terraform.tfvars   # set project_id, personal_zone, ssh_public_key
tofu init
tofu apply
tofu output -raw ssh_command
```

The project run waits up to 10 minutes for approval. If the budget does not approve automatically, the run ends with a warning saying who has to approve; run `tofu apply` again in `projects/` once the project is approved.

## Clean up

```sh
cd infra && tofu destroy
cd ../projects && tofu destroy   # releases the project and deletes everything in it permanently
```

If an `apply` fails, the ephemeral credentials stay valid until their `ttl_hours` (default 2) run out; the next run deletes expired ones.
