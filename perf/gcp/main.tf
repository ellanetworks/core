locals {
  n3_cidr   = "10.200.3.0/24"
  n6_cidr   = "10.200.6.0/24"
  gnb_alias = "10.200.3.96/28"
  ue_pool   = "10.45.0.0/16"
  ella_n3   = "10.200.3.10"
  ella_n6   = "10.200.6.10"
  trex_n3   = "10.200.3.20"
  trex_n6   = "10.200.6.20"
  tag       = "${var.name_prefix}-ella"
}

data "google_compute_network" "default" {
  name = "default"
}

resource "google_compute_network" "n3" {
  name                    = "${var.name_prefix}-n3"
  auto_create_subnetworks = false
  mtu                     = 1500
}

resource "google_compute_network" "n6" {
  name                    = "${var.name_prefix}-n6"
  auto_create_subnetworks = false
  mtu                     = 1500
}

resource "google_compute_subnetwork" "n3" {
  name          = "${var.name_prefix}-n3"
  network       = google_compute_network.n3.id
  ip_cidr_range = local.n3_cidr
}

resource "google_compute_subnetwork" "n6" {
  name          = "${var.name_prefix}-n6"
  network       = google_compute_network.n6.id
  ip_cidr_range = local.n6_cidr
}

resource "google_compute_firewall" "n3" {
  name          = "${var.name_prefix}-n3-all"
  network       = google_compute_network.n3.id
  source_ranges = ["10.0.0.0/8"]

  allow {
    protocol = "all"
  }
}

resource "google_compute_firewall" "n6" {
  name          = "${var.name_prefix}-n6-all"
  network       = google_compute_network.n6.id
  source_ranges = ["10.0.0.0/8"]

  allow {
    protocol = "all"
  }
}

resource "google_compute_firewall" "mgmt" {
  name        = "${var.name_prefix}-mgmt"
  network     = data.google_compute_network.default.id
  source_tags = [local.tag]
  target_tags = [local.tag]

  allow {
    protocol = "sctp"
  }

  allow {
    protocol = "tcp"
  }

  allow {
    protocol = "udp"
  }

  allow {
    protocol = "icmp"
  }
}

resource "google_compute_instance" "ella" {
  name                    = "${var.name_prefix}-ella"
  machine_type            = var.machine_type
  can_ip_forward          = true
  tags                    = [local.tag]
  labels                  = { purpose = "ella-perf" }
  metadata_startup_script = file("${path.module}/../vm/ella-boot.sh")
  metadata                = { ssh-keys = "${var.ssh_user}:${var.ssh_public_key}" }

  boot_disk {
    initialize_params {
      image = "ubuntu-os-cloud/ubuntu-2404-lts-amd64"
      size  = 100
      type  = "hyperdisk-balanced"
    }
  }

  scheduling {
    on_host_maintenance = "TERMINATE"
  }

  network_performance_config {
    total_egress_bandwidth_tier = "TIER_1"
  }

  network_interface {
    network  = data.google_compute_network.default.id
    nic_type = "GVNIC"

    access_config {}
  }

  network_interface {
    subnetwork = google_compute_subnetwork.n3.id
    network_ip = local.ella_n3
    nic_type   = "GVNIC"
  }

  network_interface {
    subnetwork = google_compute_subnetwork.n6.id
    network_ip = local.ella_n6
    nic_type   = "GVNIC"
  }
}

resource "google_compute_instance" "trex" {
  name                    = "${var.name_prefix}-trex"
  machine_type            = var.machine_type
  can_ip_forward          = true
  tags                    = [local.tag]
  labels                  = { purpose = "ella-perf" }
  metadata_startup_script = file("${path.module}/../vm/trex-boot.sh")
  metadata                = { ssh-keys = "${var.ssh_user}:${var.ssh_public_key}" }

  boot_disk {
    initialize_params {
      image = "ubuntu-os-cloud/ubuntu-2404-lts-amd64"
      size  = 100
      type  = "hyperdisk-balanced"
    }
  }

  scheduling {
    on_host_maintenance = "TERMINATE"
  }

  network_performance_config {
    total_egress_bandwidth_tier = "TIER_1"
  }

  network_interface {
    network  = data.google_compute_network.default.id
    nic_type = "GVNIC"

    access_config {}
  }

  network_interface {
    subnetwork = google_compute_subnetwork.n3.id
    network_ip = local.trex_n3
    nic_type   = "GVNIC"

    alias_ip_range {
      ip_cidr_range = local.gnb_alias
    }
  }

  network_interface {
    subnetwork = google_compute_subnetwork.n6.id
    network_ip = local.trex_n6
    nic_type   = "GVNIC"
  }
}

resource "google_compute_route" "ue_pool" {
  name        = "${var.name_prefix}-ue-pool"
  network     = google_compute_network.n6.id
  dest_range  = local.ue_pool
  next_hop_ip = local.ella_n6
  priority    = 100
  depends_on  = [google_compute_instance.ella, google_compute_subnetwork.n6]
}
