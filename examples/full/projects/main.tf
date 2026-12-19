# Works only from within the DHBW (campus or lab network, DHBW Wi-Fi or DHBW VPN): the DHBW Cloud APIs and OpenStack are not reachable from elsewhere.
# Stack 1: requests the project from the budget. The run waits up to 10 minutes for approval; afterwards the node ID that the second stack (../infra) needs is available.
terraform {
  required_providers {
    dhbwcloud = {
      source = "pfisterer/dhbwcloud"
    }
  }
}

provider "dhbwcloud" {}

variable "budget_id" {
  type        = string
  description = "ID of the budget the project is requested from."
}

resource "dhbwcloud_project" "lab" {
  name      = "Cloud Computing Lab Course"
  parent_id = var.budget_id
  reason    = "Lab course in the winter semester"

  # The keys are the resource IDs in the portal: cores, ram and storage (GB each).
  limits = {
    cores   = 16
    ram     = 64
    storage = 200
  }

  termination_date = "2027-03-31"
}

# Pass this value on to the infra stack as project_id.
output "project_id" {
  value = dhbwcloud_project.lab.id
}

output "openstack_project_id" {
  value = dhbwcloud_project.lab.keystone_project_id
}
