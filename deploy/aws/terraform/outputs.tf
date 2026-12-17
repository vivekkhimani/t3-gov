output "instance_id" {
  description = "EC2 instance ID of the Phase 1 vertical t3-worker host."
  value       = aws_instance.worker.id
}

output "private_ip" {
  description = "Private VPC IP address of the worker."
  value       = aws_instance.worker.private_ip
}

output "iam_role_arn" {
  description = "Least-privilege IAM role ARN attached to the worker (IMDSv2 hop-limit=1)."
  value       = aws_iam_role.worker.arn
}

output "security_group_id" {
  description = "Zero-inbound-port security group ID."
  value       = aws_security_group.worker.id
}
