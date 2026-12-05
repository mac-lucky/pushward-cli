source "null" "base" {
  communicator = "none"
}

build {
  name    = "image"
  sources = ["source.null.base"]

  provisioner "shell-local" {
    inline = ["echo installing packages", "exit 4"]
  }
}
