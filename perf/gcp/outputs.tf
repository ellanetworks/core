output "ssh_user" {
  value = var.ssh_user
}

output "ella_arch" {
  value = "amd64"
}

output "ella_public_ip" {
  value = google_compute_instance.ella.network_interface[0].access_config[0].nat_ip
}

output "trex_public_ips" {
  value = [google_compute_instance.trex.network_interface[0].access_config[0].nat_ip]
}

output "ella_mgmt_ip" {
  value = google_compute_instance.ella.network_interface[0].network_ip
}

output "trex_mgmt_ips" {
  value = [google_compute_instance.trex.network_interface[0].network_ip]
}

output "ella_n3_ip" {
  value = local.ella_n3
}

output "ella_n6_ip" {
  value = local.ella_n6
}

output "trex_n3_ips" {
  value = [local.trex_n3]
}

output "trex_n6_ips" {
  value = [local.trex_n6]
}

output "n3_gateway" {
  value = cidrhost(local.n3_cidr, 1)
}

output "n6_gateway" {
  value = cidrhost(local.n6_cidr, 1)
}

output "gnb_ips" {
  value = [for i in range(16) : cidrhost(local.gnb_alias, i)]
}

output "gnb_ips_by_trex" {
  value = [join(",", [for i in range(16) : cidrhost(local.gnb_alias, i)])]
}
