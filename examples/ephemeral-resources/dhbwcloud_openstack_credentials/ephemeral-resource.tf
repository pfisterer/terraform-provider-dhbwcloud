# Ephemeral resources brauchen OpenTofu 1.11 oder Terraform 1.10. Projekte und die Infrastruktur darin gehören in getrennte Stacks: Die Zugangsdaten gibt es erst, wenn das Projekt aktiv ist, deshalb kommt das Projekt aus dem Stack, der es angelegt hat (hier eine einfache Variable).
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
  description = "Knoten-ID des Projekts im Self-Service."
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
