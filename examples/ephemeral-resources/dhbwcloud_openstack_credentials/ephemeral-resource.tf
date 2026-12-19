# Ephemeral resources need OpenTofu 1.11 or Terraform 1.10. Projects and the infrastructure in them belong in separate stacks: the credentials only exist once the project is active, so the project comes from the stack that created it (here a plain variable).
terraform {
  required_providers {
    dhbwcloud = {
      source = "pfisterer/dhbwcloud"
    }
    openstack = {
      source  = "terraform-provider-openstack/openstack"
      version = "~> 3.0"
    }
  }
}

variable "project_id" {
  type        = string
  description = "Node ID of the project in the self-service."
}

ephemeral "dhbwcloud_openstack_credentials" "p" {
  project_id = var.project_id
  ttl_hours  = 2
}

# The openstack provider recognises authentication with an application credential by application_credential_id and _secret.
provider "openstack" {
  auth_url                      = ephemeral.dhbwcloud_openstack_credentials.p.auth_url
  region                        = ephemeral.dhbwcloud_openstack_credentials.p.region
  application_credential_id     = ephemeral.dhbwcloud_openstack_credentials.p.application_credential_id
  application_credential_secret = ephemeral.dhbwcloud_openstack_credentials.p.application_credential_secret
}
