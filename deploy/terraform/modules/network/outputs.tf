output "vpc_id" {
  value = aws_vpc.this.id
}

output "public_subnet_ids" {
  value = aws_subnet.public[*].id
}

output "private_subnet_ids" {
  value = aws_subnet.private[*].id
}

output "security_group_ids" {
  description = "Security groups by role."
  value = {
    vpc_link = aws_security_group.vpc_link.id
    alb      = aws_security_group.alb.id
    service  = aws_security_group.service.id
    database = aws_security_group.database.id
    cache    = aws_security_group.cache.id
  }
}
