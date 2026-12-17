variable "name_prefix" {
  type        = string
  default     = "t3gov"
  description = "Prefix for all provisioned AWS resources."

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,24}$", var.name_prefix))
    error_message = "name_prefix must be lowercase alphanumeric/hyphen (2-25 chars)."
  }
}

variable "vpc_id" {
  type        = string
  description = "VPC ID in the dedicated non-prod dev-agents AWS account."
}

variable "subnet_id" {
  type        = string
  description = "Private subnet ID with NAT egress (zero inbound public ports)."
}

variable "ami_id" {
  type        = string
  description = "Golden ARM64 AMI ID built by deploy/aws/packer/t3-worker.pkr.hcl."
}

variable "instance_type" {
  type        = string
  default     = "m8g.4xlarge"
  description = "Fixed-size ARM64 worker instance type (m8g.4xlarge = 16 vCPU / 64 GiB, r8g.4xlarge = 128 GiB)."

  validation {
    condition     = can(regex("^(m8g|r8g|c8g|m7g|r7g)\\.", var.instance_type))
    error_message = "Use an ARM64 Graviton instance family (m8g, r8g, c8g, m7g, r7g)."
  }
}

variable "data_volume_gb" {
  type        = number
  default     = 200
  description = "Encrypted gp3 EBS data volume formatted with XFS reflink=1 for worktrees and CoW caches."

  validation {
    condition     = var.data_volume_gb >= 50 && var.data_volume_gb <= 4000
    error_message = "data_volume_gb must be between 50 and 4000 GiB."
  }
}

variable "tailscale_auth_key_ssm_param" {
  type        = string
  description = "SSM Parameter Store SecureString name holding an ephemeral Tailscale OAuth/auth key (never stored in Terraform state)."
}

variable "tailscale_tags" {
  type        = string
  default     = "tag:t3-worker"
  description = "Comma-separated Tailscale ACL tags applied when joining the tailnet."
}

variable "enable_off_hours_stop" {
  type        = bool
  default     = false
  description = "Enable EventBridge Scheduler off-hours EC2 stop to eliminate overnight compute spend."
}

variable "off_hours_stop_cron" {
  type        = string
  default     = "cron(0 23 ? * MON-FRI *)"
  description = "EventBridge cron expression (in stop_timezone) to stop the worker off-hours."
}

variable "stop_timezone" {
  type        = string
  default     = "UTC"
  description = "IANA timezone for the off-hours stop schedule."
}

variable "bedrock_model_arns" {
  type = list(string)
  default = [
    "arn:aws:bedrock:*::foundation-model/anthropic.claude-*",
    "arn:aws:bedrock:*:*:inference-profile/*anthropic.claude-*"
  ]
  description = "Least-privilege Amazon Bedrock Claude model/inference-profile ARNs."
}

variable "otlp_endpoint" {
  type        = string
  default     = "http://127.0.0.1:4318"
  description = "Local node OTel Collector OTLP/HTTP base URL for T3 Code, Claude Code, and Codex telemetry."
}

variable "otlp_headers_ssm_param" {
  type        = string
  default     = ""
  description = "Optional SSM SecureString parameter containing T3CODE_OTLP_HEADERS (never stored in Terraform state)."
}

variable "tags" {
  type        = map(string)
  default     = {}
  description = "Additional AWS resource tags."
}
