source "null" "ssh" {
  communicator   = "ssh"
  ssh_host       = "127.0.0.1"
  ssh_username   = "packer"
  ssh_agent_auth = true
  ssh_timeout    = "15s"
}

build {
  sources = ["source.null.ssh"]

  provisioner "shell" {
    inline = ["echo Installing packages"]
  }
}
