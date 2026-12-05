source "null" "base" {
  communicator = "none"
}

build {
  name    = "image"
  sources = ["source.null.base"]

  provisioner "shell-local" {
    inline = ["echo installing packages", "sleep 1", "echo packages installed"]
  }

  provisioner "shell-local" {
    inline = ["echo hardening, step 2"]
  }
}
