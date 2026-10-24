output "api_endpoint" {
  description = "Public HTTPS address of the API."
  value       = aws_apigatewayv2_api.this.api_endpoint
}

output "api_id" {
  value = aws_apigatewayv2_api.this.id
}

output "alb_dns_name" {
  description = "Internal address of the load balancer (reachable only inside the VPC)."
  value       = aws_lb.this.dns_name
}

output "target_group_arns" {
  description = "Target group by service."
  value       = { for k, tg in aws_lb_target_group.this : k => tg.arn }
}

output "path_patterns" {
  description = "Path patterns routed to each service (for checking)."
  value       = local.service_patterns
}
