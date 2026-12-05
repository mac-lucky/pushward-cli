resource "terraform_data" "network" {
  input = "network"
}

resource "terraform_data" "db" {
  input = terraform_data.network.output

  provisioner "local-exec" {
    command = "echo migrating schema; sleep 11; echo schema ready"
  }
}

resource "terraform_data" "app" {
  input = "app"
}
