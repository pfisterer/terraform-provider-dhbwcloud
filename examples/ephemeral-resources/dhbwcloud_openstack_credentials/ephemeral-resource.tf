# Ephemeral resources need OpenTofu 1.11 or Terraform 1.10. Projects and the infrastructure inside them belong in separate stacks: the credentials exist only once the project is active, so the project comes from the stack that created it (here a plain variable).
variable "project_id" {
  type        = string
  description = "Node ID of the project in the self-service."
}

ephemeral "dhbwcloud_openstack_credentials" "p" {
  project_id = var.project_id
  ttl_hours  = 2
}

provider "openstack" {
  auth_url                      = ephemeral.dhbwcloud_openstack_credentials.p.auth_url
  region                        = ephemeral.dhbwcloud_openstack_credentials.p.region
  auth_type                     = "v3applicationcredential"
  application_credential_id     = ephemeral.dhbwcloud_openstack_credentials.p.application_credential_id
  application_credential_secret = ephemeral.dhbwcloud_openstack_credentials.p.application_credential_secret
}
