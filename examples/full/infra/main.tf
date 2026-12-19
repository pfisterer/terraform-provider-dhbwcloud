# Stack 2: creates infrastructure in the approved project. Ephemeral resources need OpenTofu 1.11 or Terraform 1.10. The credentials end up in neither state nor plan.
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

provider "dhbwcloud" {}

variable "project_id" {
  type        = string
  description = "Node ID of the project in the self-service (output project_id of the projects stack)."
}

variable "image_name" {
  type    = string
  default = "Ubuntu 24.04"
}

variable "flavor_name" {
  type    = string
  default = "m1.small"
}

variable "network_name" {
  type    = string
  default = "provider"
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

resource "openstack_compute_instance_v2" "vm" {
  name        = "demo"
  image_name  = var.image_name
  flavor_name = var.flavor_name

  network {
    name = var.network_name
  }
}
