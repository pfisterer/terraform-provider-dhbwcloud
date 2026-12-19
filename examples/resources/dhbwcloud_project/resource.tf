# Requests a project from the budget and waits up to 10 minutes for approval. If the budget does not approve automatically, the run ends after the wait time with a warning that says who has to approve; the project stays in the state as a request (status = pending). CAUTION: tofu destroy deletes the project permanently, together with everything running in it.
resource "dhbwcloud_project" "lab" {
  name      = "Cloud Computing Lab Course"
  parent_id = "b_1234" # ID of the budget the project is requested from
  reason    = "Lab course in the winter semester"

  # The keys are the resource IDs in the portal: cores, ram and storage (GB each).
  limits = {
    cores   = 16
    ram     = 64
    storage = 200
  }

  termination_date = "2027-03-31"

  members = [
    { token = "user:lecturer@dhbw.de", role = "member" },
    { token = "group:course-2026", role = "reader" },
  ]

  # wait_for_active = false  # do not wait for approval
  # wait_timeout    = "30m"
}

output "openstack_project_id" {
  value = dhbwcloud_project.lab.keystone_project_id
}
