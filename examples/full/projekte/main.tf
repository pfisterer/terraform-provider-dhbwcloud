# Stack 1: beantragt das Projekt beim Budget. Der Lauf wartet bis zu 10 Minuten auf die Genehmigung; danach gibt es die Knoten-ID, die der zweite Stack (../infra) braucht.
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
  description = "ID des Budgets, bei dem das Projekt beantragt wird."
}

resource "dhbwcloud_project" "lab" {
  name      = "Praktikum Cloud Computing"
  parent_id = var.budget_id
  reason    = "Praktikum im Wintersemester"

  # Schlüssel sind die IDs der Ressourcen im Portal: cores (Kerne), ram und storage (jeweils GB).
  limits = {
    cores   = 16
    ram     = 64
    storage = 200
  }

  termination_date = "2027-03-31"
}

# Diesen Wert als project_id an den Stack infra weitergeben.
output "project_id" {
  value = dhbwcloud_project.lab.id
}

output "openstack_project_id" {
  value = dhbwcloud_project.lab.keystone_project_id
}
