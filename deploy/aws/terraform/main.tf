locals {
  common_tags = merge(
    {
      Project   = "t3-gov"
      ManagedBy = "terraform"
      Plane     = "cloud-worker"
    },
    var.tags,
  )
}

data "aws_region" "current" {}
data "aws_caller_identity" "current" {}

# Zero inbound ports: all developer and hub access flows over Tailscale WireGuard E2EE.
resource "aws_security_group" "worker" {
  name_prefix = "${var.name_prefix}-worker-"
  description = "t3-gov cloud worker: zero inbound ports, egress-only via Tailscale E2EE"
  vpc_id      = var.vpc_id

  tags = merge(local.common_tags, {
    Name = "${var.name_prefix}-worker-sg"
  })

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_vpc_security_group_egress_rule" "https_egress" {
  security_group_id = aws_security_group.worker.id
  description       = "Outbound HTTPS (Bedrock, GitHub, Tailscale control, package registries)"
  cidr_ipv4         = "0.0.0.0/0"
  from_port         = 443
  to_port           = 443
  ip_protocol       = "tcp"
}

resource "aws_vpc_security_group_egress_rule" "tailscale_udp" {
  security_group_id = aws_security_group.worker.id
  description       = "Outbound WireGuard / STUN UDP for direct Tailscale mesh"
  cidr_ipv4         = "0.0.0.0/0"
  from_port         = 41641
  to_port           = 41641
  ip_protocol       = "udp"
}

resource "aws_vpc_security_group_egress_rule" "dns_udp" {
  security_group_id = aws_security_group.worker.id
  description       = "Outbound DNS"
  cidr_ipv4         = "0.0.0.0/0"
  from_port         = 53
  to_port           = 53
  ip_protocol       = "udp"
}

# Dedicated least-privilege IAM role: Bedrock invoke + SSM Session Manager + Tailscale bootstrap param only.
data "aws_iam_policy_document" "ec2_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "worker" {
  name_prefix        = "${var.name_prefix}-worker-"
  assume_role_policy = data.aws_iam_policy_document.ec2_assume.json
  tags               = local.common_tags
}

data "aws_iam_policy_document" "worker_permissions" {
  statement {
    sid       = "BedrockClaudeInvoke"
    actions   = ["bedrock:InvokeModel", "bedrock:InvokeModelWithResponseStream"]
    resources = var.bedrock_model_arns
  }

  statement {
    sid     = "TailscaleEphemeralBootstrapKey"
    actions = ["ssm:GetParameter"]
    resources = [
      "arn:aws:ssm:${data.aws_region.current.name}:${data.aws_caller_identity.current.account_id}:parameter/${trimprefix(var.tailscale_auth_key_ssm_param, "/")}"
    ]
  }

  statement {
    sid = "CloudWatchTelemetry"
    actions = [
      "logs:CreateLogGroup",
      "logs:CreateLogStream",
      "logs:PutLogEvents",
      "cloudwatch:PutMetricData"
    ]
    resources = ["*"]
  }
}

resource "aws_iam_role_policy" "worker" {
  name_prefix = "${var.name_prefix}-worker-"
  role        = aws_iam_role.worker.id
  policy      = data.aws_iam_policy_document.worker_permissions.json
}

resource "aws_iam_role_policy_attachment" "ssm_core" {
  role       = aws_iam_role.worker.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_instance_profile" "worker" {
  name_prefix = "${var.name_prefix}-worker-"
  role        = aws_iam_role.worker.name
  tags        = local.common_tags
}

# Fixed-size Phase 1 vertical ARM64 host running identical govd + t3 serve --tailscale-serve.
resource "aws_instance" "worker" {
  ami                    = var.ami_id
  instance_type          = var.instance_type
  subnet_id              = var.subnet_id
  vpc_security_group_ids = [aws_security_group.worker.id]
  iam_instance_profile   = aws_iam_instance_profile.worker.name

  # Strictly enforce IMDSv2 with hop-limit=1 so containers cannot read host IAM credentials.
  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
    instance_metadata_tags      = "enabled"
  }

  root_block_device {
    volume_size           = 60
    volume_type           = "gp3"
    encrypted             = true
    delete_on_termination = true
  }

  ebs_block_device {
    device_name           = "/dev/sdf"
    volume_size           = var.data_volume_gb
    volume_type           = "gp3"
    iops                  = 6000
    throughput            = 400
    encrypted             = true
    delete_on_termination = false
  }

  user_data_replace_on_change = false
  user_data = templatefile("${path.module}/user_data.sh.tftpl", {
    tailscale_ssm_param = var.tailscale_auth_key_ssm_param
    tailscale_tags      = var.tailscale_tags
    hostname            = "${var.name_prefix}-worker-01"
    aws_region          = data.aws_region.current.name
    otlp_endpoint       = var.otlp_endpoint
  })

  tags = merge(local.common_tags, {
    Name = "${var.name_prefix}-worker-01"
    Role = "t3-worker"
  })
}

# Optional off-hours stop schedule ($0 compute burn nights/weekends; preserves encrypted EBS caches).
data "aws_iam_policy_document" "scheduler_assume" {
  count = var.enable_off_hours_stop ? 1 : 0
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["scheduler.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "off_hours_stop" {
  count              = var.enable_off_hours_stop ? 1 : 0
  name_prefix        = "${var.name_prefix}-stop-sched-"
  assume_role_policy = data.aws_iam_policy_document.scheduler_assume[0].json
  tags               = local.common_tags
}

data "aws_iam_policy_document" "off_hours_stop" {
  count = var.enable_off_hours_stop ? 1 : 0
  statement {
    actions   = ["ec2:StopInstances"]
    resources = [aws_instance.worker.arn]
  }
}

resource "aws_iam_role_policy" "off_hours_stop" {
  count       = var.enable_off_hours_stop ? 1 : 0
  name_prefix = "${var.name_prefix}-stop-ec2-"
  role        = aws_iam_role.off_hours_stop[0].id
  policy      = data.aws_iam_policy_document.off_hours_stop[0].json
}

resource "aws_scheduler_schedule" "off_hours_stop" {
  count                        = var.enable_off_hours_stop ? 1 : 0
  name_prefix                  = "${var.name_prefix}-off-hours-stop-"
  schedule_expression          = var.off_hours_stop_cron
  schedule_expression_timezone = var.stop_timezone

  flexible_time_window {
    mode = "OFF"
  }

  target {
    arn      = "arn:aws:scheduler:::aws-sdk:ec2:stopInstances"
    role_arn = aws_iam_role.off_hours_stop[0].arn
    input = jsonencode({
      InstanceIds = [aws_instance.worker.id]
    })
  }
}
