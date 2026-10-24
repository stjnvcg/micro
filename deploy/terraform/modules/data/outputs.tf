output "database_address" {
  value = aws_db_instance.this.address
}

output "cache_address" {
  description = "Primary endpoint of the cache (TLS on port 6379)."
  value       = aws_elasticache_replication_group.this.primary_endpoint_address
}

output "secret_arns" {
  description = "ARN of each service's secret. Keys: database_url, db_password, redis_auth_token (as far as the service needs them)."
  value       = { for k, s in aws_secretsmanager_secret.service : k => s.arn }
}

output "databases_ready" {
  description = "Changes when the databases were (re)prepared. Services depend on it so that they never start before their database exists."
  value       = terraform_data.db_init.id
}
