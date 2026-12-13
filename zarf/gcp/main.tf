# Provision a Compute Engine VM and a separate data disk to test persistence across VM replacement.
terraform {
  required_version = "~> 1.13.0"
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "7.10.0"
    }
  }
}

variable "project_id" {
  type        = string
  description = "Existing Google Cloud project dedicated to the host replacement test."
}

variable "zone" {
  type    = string
  default = "us-central1-a"
}

locals {
  region = substr(var.zone, 0, length(var.zone) - 2)
}

provider "google" {
  project = var.project_id
  region  = local.region
  zone    = var.zone
}

resource "google_compute_network" "lab" {
  name                    = "goobs"
  auto_create_subnetworks = false
}

resource "google_compute_subnetwork" "lab" {
  name          = "goobs"
  network       = google_compute_network.lab.id
  region        = local.region
  ip_cidr_range = "10.79.0.0/24"
}

# Public artifacts only. This module grants the VM no IAM roles.
resource "google_service_account" "vm" {
  account_id   = "goobs-host"
  display_name = "Go Observability Engine VM"
}

resource "google_compute_firewall" "iap" {
  name                    = "goobs-ssh-from-iap"
  network                 = google_compute_network.lab.id
  direction               = "INGRESS"
  source_ranges           = ["35.235.240.0/20"]
  target_service_accounts = [google_service_account.vm.email]
  allow {
    protocol = "tcp"
    ports    = ["22"]
  }
}

resource "google_compute_disk" "data" {
  name = "goobs-data"
  zone = var.zone
  type = "pd-balanced"
  size = 30

  lifecycle {
    prevent_destroy = true
  }
}

resource "google_compute_instance" "lab" {
  name         = "goobs"
  zone         = var.zone
  machine_type = "e2-standard-4"

  boot_disk {
    auto_delete = true
    initialize_params {
      image = "ubuntu-os-cloud/ubuntu-2404-lts-amd64"
      size  = 30
      type  = "pd-balanced"
    }
  }

  # An existing zonal disk attachment is retained when the VM is deleted.
  attached_disk {
    source      = google_compute_disk.data.self_link
    device_name = "goobs-data"
  }

  network_interface {
    subnetwork = google_compute_subnetwork.lab.id
    access_config {} # Ephemeral external IPv4 for outbound package and image pulls.
  }

  service_account {
    email  = google_service_account.vm.email
    scopes = []
  }

  scheduling {
    instance_termination_action = "STOP"
    max_run_duration {
      seconds = 7200
    }
  }

  metadata = {
    enable-oslogin         = "TRUE"
    block-project-ssh-keys = "TRUE"
  }
  metadata_startup_script = file("${path.module}/startup.sh")
}
