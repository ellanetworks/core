locals {
  vpc_cidr  = "10.200.0.0/16"
  mgmt_cidr = "10.200.0.0/24"
  n3_cidr   = "10.200.3.0/24"
  n6_cidr   = "10.200.6.0/24"
  ue_pool   = "10.45.0.0/16"
  ella_mgmt = "10.200.0.10"
  ella_n3   = "10.200.3.10"
  ella_n6   = "10.200.6.10"
  trex_mgmt = [for k in range(var.trex_count) : cidrhost(local.mgmt_cidr, 20 + k)]
  trex_n3   = [for k in range(var.trex_count) : cidrhost(local.n3_cidr, 20 + k)]
  trex_n6   = [for k in range(var.trex_count) : cidrhost(local.n6_cidr, 20 + k)]
  gnb_ips   = [for i in range(var.gnbs) : cidrhost(local.n3_cidr, 64 + i)]
  gnb_split = [for k in range(var.trex_count) : [for i, ip in local.gnb_ips : ip if i % var.trex_count == k]]
}

data "aws_ssm_parameter" "ubuntu" {
  for_each = toset(distinct([var.ella_arch, "amd64"]))
  name     = "/aws/service/canonical/ubuntu/server/24.04/stable/current/${each.key}/hvm/ebs-gp3/ami-id"
}

resource "aws_vpc" "perf" {
  cidr_block           = local.vpc_cidr
  enable_dns_hostnames = true
  tags                 = { Name = var.name_prefix }
}

resource "aws_internet_gateway" "perf" {
  vpc_id = aws_vpc.perf.id
}

resource "aws_subnet" "mgmt" {
  vpc_id            = aws_vpc.perf.id
  cidr_block        = local.mgmt_cidr
  availability_zone = var.availability_zone
  tags              = { Name = "${var.name_prefix}-mgmt" }
}

resource "aws_subnet" "n3" {
  vpc_id            = aws_vpc.perf.id
  cidr_block        = local.n3_cidr
  availability_zone = var.availability_zone
  tags              = { Name = "${var.name_prefix}-n3" }
}

resource "aws_subnet" "n6" {
  vpc_id            = aws_vpc.perf.id
  cidr_block        = local.n6_cidr
  availability_zone = var.availability_zone
  tags              = { Name = "${var.name_prefix}-n6" }
}

resource "aws_route_table" "mgmt" {
  vpc_id = aws_vpc.perf.id

  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.perf.id
  }
}

resource "aws_route_table_association" "mgmt" {
  subnet_id      = aws_subnet.mgmt.id
  route_table_id = aws_route_table.mgmt.id
}

resource "aws_route_table" "n6" {
  vpc_id = aws_vpc.perf.id

  route {
    cidr_block           = local.ue_pool
    network_interface_id = aws_network_interface.ella_n6.id
  }
}

resource "aws_route_table_association" "n6" {
  subnet_id      = aws_subnet.n6.id
  route_table_id = aws_route_table.n6.id
}

resource "aws_security_group" "perf" {
  name   = var.name_prefix
  vpc_id = aws_vpc.perf.id

  ingress {
    protocol    = "-1"
    from_port   = 0
    to_port     = 0
    cidr_blocks = ["10.0.0.0/8"]
  }

  ingress {
    protocol    = "tcp"
    from_port   = 22
    to_port     = 22
    cidr_blocks = [var.ssh_cidr]
  }

  egress {
    protocol    = "-1"
    from_port   = 0
    to_port     = 0
    cidr_blocks = ["0.0.0.0/0"]
  }
}

resource "aws_placement_group" "perf" {
  count    = var.placement_group ? 1 : 0
  name     = var.name_prefix
  strategy = "cluster"
}

resource "aws_key_pair" "perf" {
  key_name   = var.name_prefix
  public_key = var.ssh_public_key
}

resource "aws_network_interface" "ella_mgmt" {
  subnet_id       = aws_subnet.mgmt.id
  private_ips     = [local.ella_mgmt]
  security_groups = [aws_security_group.perf.id]
}

resource "aws_network_interface" "ella_n3" {
  subnet_id         = aws_subnet.n3.id
  private_ips       = [local.ella_n3]
  security_groups   = [aws_security_group.perf.id]
  source_dest_check = false
}

resource "aws_network_interface" "ella_n6" {
  subnet_id         = aws_subnet.n6.id
  private_ips       = [local.ella_n6]
  security_groups   = [aws_security_group.perf.id]
  source_dest_check = false
}

resource "aws_network_interface" "trex_mgmt" {
  count           = var.trex_count
  subnet_id       = aws_subnet.mgmt.id
  private_ips     = [local.trex_mgmt[count.index]]
  security_groups = [aws_security_group.perf.id]
}

resource "aws_network_interface" "trex_n3" {
  count             = var.trex_count
  subnet_id         = aws_subnet.n3.id
  private_ips       = concat([local.trex_n3[count.index]], local.gnb_split[count.index])
  security_groups   = [aws_security_group.perf.id]
  source_dest_check = false
}

resource "aws_network_interface" "trex_n6" {
  count             = var.trex_count
  subnet_id         = aws_subnet.n6.id
  private_ips       = [local.trex_n6[count.index]]
  security_groups   = [aws_security_group.perf.id]
  source_dest_check = false
}

resource "aws_launch_template" "ella" {
  name_prefix = "${var.name_prefix}-ella-"

  network_interfaces {
    device_index         = 0
    network_interface_id = aws_network_interface.ella_mgmt.id
  }

  network_interfaces {
    device_index         = 1
    network_interface_id = aws_network_interface.ella_n3.id
    ena_queue_count      = var.ella_ena_queues
  }

  network_interfaces {
    device_index         = 2
    network_interface_id = aws_network_interface.ella_n6.id
    ena_queue_count      = var.ella_ena_queues
  }
}

resource "aws_instance" "ella" {
  ami               = data.aws_ssm_parameter.ubuntu[var.ella_arch].value
  instance_type     = var.ella_instance_type
  key_name          = aws_key_pair.perf.key_name
  placement_group   = var.placement_group ? aws_placement_group.perf[0].name : null
  availability_zone = var.availability_zone
  user_data         = file("${path.module}/../vm/ella-boot.sh")
  tags              = { Name = "${var.name_prefix}-ella" }

  launch_template {
    id      = aws_launch_template.ella.id
    version = aws_launch_template.ella.latest_version
  }

  root_block_device {
    volume_size = 50
    volume_type = "gp3"
  }
}

resource "aws_launch_template" "trex" {
  count       = var.trex_count
  name_prefix = "${var.name_prefix}-trex-${count.index}-"

  network_interfaces {
    device_index         = 0
    network_interface_id = aws_network_interface.trex_mgmt[count.index].id
  }

  network_interfaces {
    device_index         = 1
    network_interface_id = aws_network_interface.trex_n3[count.index].id
    ena_queue_count      = var.trex_ena_queues
  }

  network_interfaces {
    device_index         = 2
    network_interface_id = aws_network_interface.trex_n6[count.index].id
    ena_queue_count      = var.trex_ena_queues
  }
}

resource "aws_instance" "trex" {
  count             = var.trex_count
  ami               = data.aws_ssm_parameter.ubuntu["amd64"].value
  instance_type     = var.trex_instance_type
  key_name          = aws_key_pair.perf.key_name
  placement_group   = var.placement_group ? aws_placement_group.perf[0].name : null
  availability_zone = var.availability_zone
  user_data         = file("${path.module}/../vm/trex-boot.sh")
  tags              = { Name = "${var.name_prefix}-trex-${count.index}" }

  dynamic "instance_market_options" {
    for_each = var.trex_spot ? [1] : []

    content {
      market_type = "spot"
    }
  }

  launch_template {
    id      = aws_launch_template.trex[count.index].id
    version = aws_launch_template.trex[count.index].latest_version
  }

  root_block_device {
    volume_size = 50
    volume_type = "gp3"
  }
}

resource "aws_eip" "ella" {
  domain            = "vpc"
  network_interface = aws_network_interface.ella_mgmt.id
  depends_on        = [aws_internet_gateway.perf, aws_instance.ella]
}

resource "aws_eip" "trex" {
  count             = var.trex_count
  domain            = "vpc"
  network_interface = aws_network_interface.trex_mgmt[count.index].id
  depends_on        = [aws_internet_gateway.perf, aws_instance.trex]
}
