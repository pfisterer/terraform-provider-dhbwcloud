# Changelog

All notable changes to this provider are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), versions follow [Semantic Versioning](https://semver.org/).

## [0.1.3] - 2026-12-19

### Added

- README and registry documentation introduce the DHBW Cloud for readers from outside, with links to https://dhbw.cloud and https://www.dhbw.de.

### Fixed

- GitHub release notes are taken from this changelog again (the goreleaser changelog was disabled, which dropped them).

## [0.1.2] - 2026-12-19

### Added

- Quick start in the README and a complete getting-started guide in the registry documentation: getting the API tokens from the portal, `credentials.json`, configuration order, typical two-stack setup and limitations.
- `import.sh` examples, so the registry documentation shows an Import section for `dhbwcloud_project`, `dhbwcloud_dns_zone` and `dhbwcloud_dns_record`.
- `examples/full/README.md` with the order of the stacks and `terraform.tfvars.example` files for both stacks.
- This changelog; the GitHub release notes are taken from it.
- A prominent note in the README, the registry documentation and the examples that the provider only works from within the DHBW (campus or lab network, Wi-Fi, VPN).

### Changed

- The examples use the DHBW Cloud as it is: image `Ubuntu 24.04` looked up by a data source, flavor `gp1.small`, the shared IPv6 network `DHBWV6`, an SSH key pair, a security group with an IPv6 rule, and DNS names below the personal zone `<name>.users.dhbw.site`.
- CI uses current major versions of all actions.

## [0.1.1] - 2026-12-19

### Changed

- The repository is in English: README, documentation templates, examples, schema descriptions, diagnostics, error messages, comments and tests.

## [0.1.0] - 2026-12-19

### Added

- Initial release: resources `dhbwcloud_project`, `dhbwcloud_dns_zone` and `dhbwcloud_dns_record`, data sources `dhbwcloud_project` and `dhbwcloud_projects`, and the ephemeral resource `dhbwcloud_openstack_credentials`.
- Signed releases for the OpenTofu and Terraform registries.
