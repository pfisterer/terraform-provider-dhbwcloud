# Beantragt ein Projekt beim Budget und wartet bis zu 10 Minuten auf die Genehmigung. Genehmigt das Budget nicht automatisch, endet der Lauf nach der Wartezeit mit einer Warnung, die sagt, wer genehmigen muss; das Projekt bleibt als Antrag (status = pending) im State. ACHTUNG: tofu destroy löscht das Projekt endgültig mit allem, was darin läuft.
resource "dhbwcloud_project" "lab" {
  name      = "Praktikum Cloud Computing"
  parent_id = "b_1234" # ID des Budgets, bei dem das Projekt beantragt wird
  reason    = "Praktikum im Wintersemester"

  # Schlüssel sind die IDs der Ressourcen im Portal: cores (Kerne), ram und storage (jeweils GB).
  limits = {
    cores   = 16
    ram     = 64
    storage = 200
  }

  termination_date = "2027-03-31"

  members = [
    { token = "user:dozent@dhbw.de", role = "member" },
    { token = "group:kurs-2026", role = "reader" },
  ]

  # wait_for_active = false  # nicht auf die Genehmigung warten
  # wait_timeout    = "30m"
}

output "openstack_project_id" {
  value = dhbwcloud_project.lab.keystone_project_id
}
