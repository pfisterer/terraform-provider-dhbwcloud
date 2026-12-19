# Stack 2: legt Infrastruktur im genehmigten Projekt an. Ephemeral resources brauchen OpenTofu 1.11 oder Terraform 1.10. Die Zugangsdaten landen weder in State noch in Plan.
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
  description = "Knoten-ID des Projekts im Self-Service (Ausgabe project_id des Stacks projekte)."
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

# Der openstack-Provider erkennt die Anmeldung mit Application Credential an application_credential_id und _secret.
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
