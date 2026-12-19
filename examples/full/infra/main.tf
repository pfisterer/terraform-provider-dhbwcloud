# Works only from within the DHBW (campus or lab network, DHBW Wi-Fi or DHBW VPN): the DHBW Cloud APIs and OpenStack are not reachable from elsewhere.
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

variable "ssh_public_key" {
  type        = string
  description = "Public SSH key that is installed for the user ubuntu, e.g. the content of ~/.ssh/id_ed25519.pub."
}

variable "personal_zone" {
  type        = string
  description = "Your personal DNS zone (shown in the portal under DNS zones), e.g. alice.users.dhbw.site. The VM gets the AAAA record demo.<zone>."
}

variable "flavor_name" {
  type    = string
  default = "gp1.small"
}

variable "network_name" {
  type        = string
  default     = "DHBWV6"
  description = "Shared network with public IPv6 addresses. IPv4 (DHBWv4) is only available on request."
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

# The exact image name may carry a suffix, so it is looked up by a pattern.
data "openstack_images_image_v2" "ubuntu" {
  name_regex  = "^Ubuntu 24\\.04"
  most_recent = true
}

resource "openstack_compute_keypair_v2" "demo" {
  name       = "demo"
  public_key = var.ssh_public_key
}

# The default security group already allows SSH (IPv4 and IPv6) and ICMP over IPv4. Rules for other services need ::/0 for IPv6 (0.0.0.0/0 only covers IPv4). All services are reachable from the DHBW network or VPN only.
resource "openstack_networking_secgroup_v2" "web" {
  name        = "web"
  description = "HTTP and HTTPS over IPv6"
}

resource "openstack_networking_secgroup_rule_v2" "web" {
  for_each = toset(["80", "443"])

  security_group_id = openstack_networking_secgroup_v2.web.id
  direction         = "ingress"
  ethertype         = "IPv6"
  protocol          = "tcp"
  port_range_min    = tonumber(each.value)
  port_range_max    = tonumber(each.value)
  remote_ip_prefix  = "::/0"
}

resource "openstack_compute_instance_v2" "vm" {
  name            = "demo"
  image_id        = data.openstack_images_image_v2.ubuntu.id
  flavor_name     = var.flavor_name
  key_pair        = openstack_compute_keypair_v2.demo.name
  security_groups = ["default", openstack_networking_secgroup_v2.web.name]

  network {
    name = var.network_name
  }
}

# Optional third step: a name for the VM in your personal zone. The record is written with the DNS API token, the zone already exists.
resource "dhbwcloud_dns_record" "vm" {
  zone  = var.personal_zone
  name  = "demo"
  type  = "AAAA"
  value = openstack_compute_instance_v2.vm.network[0].fixed_ip_v6
}

output "vm_ipv6" {
  value = openstack_compute_instance_v2.vm.network[0].fixed_ip_v6
}

output "ssh_command" {
  value = "ssh ubuntu@${openstack_compute_instance_v2.vm.network[0].fixed_ip_v6}"
}

output "vm_name" {
  value = "demo.${var.personal_zone}"
}
