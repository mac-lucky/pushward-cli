source "null" "ssh" {
  communicator         = "ssh"
  ssh_host             = "sshd"
  ssh_username         = "packer"
  ssh_private_key_file = "id_ed25519"
  ssh_timeout          = "2m"
}

build {
  sources = ["source.null.ssh"]

  provisioner "shell" {
    inline = ["echo Installing packages", "sleep 2"]
  }

  provisioner "shell" {
    inline = ["echo Hardening SSH", "sleep 2"]
  }
}
