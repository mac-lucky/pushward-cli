# A data source read during the plan, and one deferred to the apply because
# its config waits on a resource.
data "terraform_remote_state" "seed" {
  backend = "local"
  config = {
    path = "${path.module}/seed.tfstate"
  }
}

resource "terraform_data" "a" {
  input = "${path.module}/seed.tfstate"
}

data "terraform_remote_state" "after_a" {
  backend = "local"
  config = {
    path = terraform_data.a.output
  }
}

resource "terraform_data" "b" {
  input = data.terraform_remote_state.after_a.outputs

  provisioner "local-exec" {
    command = "sleep 1"
  }
}
