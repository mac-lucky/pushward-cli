resource "terraform_data" "network" {
  input = "network"
}

resource "terraform_data" "app" {
  input = terraform_data.network.output

  provisioner "local-exec" {
    command = "echo deploying app; exit 3"
  }
}
