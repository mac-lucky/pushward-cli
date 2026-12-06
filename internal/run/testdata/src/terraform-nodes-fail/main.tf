locals {
  nodes = ["cp-1", "cp-2", "cp-3", "worker-1", "worker-2", "worker-3"]
}
resource "terraform_data" "node" {
  for_each = toset(local.nodes)
  provisioner "local-exec" {
    command = each.key == "worker-2" ? "sleep 11 && cat /etc/kubernetes/admin.conf" : "sleep 12"
  }
}
