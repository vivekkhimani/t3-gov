packer {
  required_version = ">= 1.11.0"
  required_plugins {
    amazon = {
      source  = "github.com/hashicorp/amazon"
      version = "~> 1.3"
    }
  }
}

variable "aws_region" {
  type        = string
  default     = "us-east-1"
  description = "AWS region where the Golden AMI is built."
}

variable "instance_type" {
  type        = string
  default     = "m8g.large"
  description = "ARM64 Graviton builder instance type."
}

variable "gov_version" {
  type        = string
  default     = "latest"
  description = "t3-gov release version or 'source' to install."
}

variable "repo_warmup_script" {
  type        = string
  default     = ""
  description = "Optional path to a repo-specific warmup script (pre-pull ECR images, language runtimes)."
}

locals {
  timestamp = regex_replace(timestamp(), "[- TZ:]", "")
}

source "amazon-ebs" "t3_worker_arm64" {
  region        = var.aws_region
  instance_type = var.instance_type

  source_ami_filter {
    filters = {
      name                = "ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-arm64-server-*"
      root-device-type    = "ebs"
      virtualization-type = "hvm"
    }
    most_recent = true
    owners      = ["099720109477"] # Canonical
  }

  ssh_username = "ubuntu"
  ami_name     = "t3-gov-worker-arm64-${local.timestamp}"
  ami_description = "Nightly t3-gov + T3 Code ARM64 worker Golden AMI (Ubuntu 24.04, XFS reflink, Tailscale, Docker, Playwright)"

  # Enforce IMDSv2 on the temporary Packer builder instance too.
  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  launch_block_device_mappings {
    device_name           = "/dev/sda1"
    volume_size           = 60
    volume_type           = "gp3"
    encrypted             = true
    delete_on_termination = true
  }

  tags = {
    Name       = "t3-gov-worker-arm64"
    Project    = "t3-gov"
    ManagedBy  = "packer"
    GovVersion = var.gov_version
    BuildDate  = local.timestamp
  }
}

build {
  name    = "t3-gov-worker"
  sources = ["source.amazon-ebs.t3_worker_arm64"]

  provisioner "shell" {
    inline = [
      "set -euo pipefail",
      "export DEBIAN_FRONTEND=noninteractive",
      "sudo apt-get update",
      "sudo apt-get upgrade -y",
      "sudo apt-get install -y --no-install-recommends ca-certificates curl gnupg jq git build-essential xfsprogs ripgrep unzip amazon-ecr-credential-helper",

      # Install Docker CE (official repo) and enable ubuntu user access.
      "sudo install -m 0755 -d /etc/apt/keyrings",
      "curl -fsSL https://download.docker.com/linux/ubuntu/gpg | sudo gpg --dearmor -o /etc/apt/keyrings/docker.gpg",
      "sudo chmod a+r /etc/apt/keyrings/docker.gpg",
      "echo \"deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.gpg] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo $VERSION_CODENAME) stable\" | sudo tee /etc/apt/sources.list.d/docker.list >/dev/null",
      "sudo apt-get update",
      "sudo apt-get install -y --no-install-recommends docker-ce docker-ce-cli containerd.io docker-compose-plugin",
      "sudo usermod -aG docker ubuntu",

      # Install Tailscale (joined at boot via ephemeral OAuth key; zero secrets baked into AMI).
      "curl -fsSL https://tailscale.com/install.sh | sh",

      # Enable systemd --user lingering for ubuntu so govd + t3 serve survive logout.
      "sudo loginctl enable-linger ubuntu",

      # Prepare XFS reflink data mountpoint, shared Playwright cache, and T3 managed policy dir.
      "sudo mkdir -p /var/lib/t3gov /ms-playwright /etc/t3code",
      "sudo chown -R ubuntu:ubuntu /var/lib/t3gov /ms-playwright",

      # Clean apt caches and ensure zero transient secrets remain in the AMI.
      "sudo apt-get clean",
      "sudo rm -rf /var/lib/apt/lists/* /tmp/* ~/.ssh/authorized_keys"
    ]
  }

  # Bake /etc/t3code/policy.json locking connect=false, Bedrock IAM, telemetry=false, and idle compaction.
  provisioner "file" {
    source      = "${path.root}/t3code-policy.json"
    destination = "/tmp/t3code-policy.json"
  }

  provisioner "shell" {
    inline = [
      "sudo install -m 0644 /tmp/t3code-policy.json /etc/t3code/policy.json",
      "rm -f /tmp/t3code-policy.json"
    ]
  }

  # Install XFS reflink data-volume mount helper run once on first boot.
  provisioner "shell" {
    inline = [
      "sudo tee /usr/local/bin/t3gov-init-xfs.sh >/dev/null <<'EOF'",
      "#!/usr/bin/env bash",
      "set -euo pipefail",
      "DEV=\"${1:-/dev/nvme1n1}\"",
      "MNT=\"${2:-/var/lib/t3gov}\"",
      "if [ ! -b \"$DEV\" ]; then exit 0; fi",
      "if ! blkid \"$DEV\" >/dev/null 2>&1; then",
      "  mkfs.xfs -m reflink=1,crc=1 \"$DEV\"",
      "fi",
      "mkdir -p \"$MNT\"",
      "if ! mountpoint -q \"$MNT\"; then",
      "  mount -o noatime \"$DEV\" \"$MNT\"",
      "fi",
      "chown -R ubuntu:ubuntu \"$MNT\"",
      "EOF",
      "sudo chmod 0755 /usr/local/bin/t3gov-init-xfs.sh"
    ]
  }
}
