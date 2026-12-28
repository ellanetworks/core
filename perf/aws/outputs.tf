output "ssh_user" {
  value = var.ssh_user
}

output "ella_arch" {
  value = var.ella_arch
}

output "ella_public_ip" {
  value = aws_eip.ella.public_ip
}

output "ella_mgmt_ip" {
  value = local.ella_mgmt
}

output "ella_n3_ip" {
  value = local.ella_n3
}

output "ella_n6_ip" {
  value = local.ella_n6
}

output "trex_public_ips" {
  value = aws_eip.trex[*].public_ip
}

output "trex_mgmt_ips" {
  value = local.trex_mgmt
}

output "trex_n3_ips" {
  value = local.trex_n3
}

output "trex_n6_ips" {
  value = local.trex_n6
}

output "n3_gateway" {
  value = cidrhost(local.n3_cidr, 1)
}

output "n6_gateway" {
  value = cidrhost(local.n6_cidr, 1)
}

output "gnb_ips" {
  value = local.gnb_ips
}

output "gnb_ips_by_trex" {
  value = [for l in local.gnb_split : join(",", l)]
}
