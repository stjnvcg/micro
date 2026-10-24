terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }
}

variable "name_prefix" {
  description = "Prefix of the repository names, for example \"micro-staging\"."
  type        = string
}

variable "services" {
  description = "Services that get an image repository."
  type        = set(string)
}

variable "force_delete" {
  description = "Delete repositories that still hold images when they are destroyed. Convenient for a throwaway environment, dangerous elsewhere."
  type        = bool
  default     = false
}

variable "keep_images" {
  description = "How many tagged images to keep per repository."
  type        = number
  default     = 15
}

resource "aws_ecr_repository" "this" {
  for_each = var.services

  name         = "${var.name_prefix}-${each.key}"
  force_delete = var.force_delete

  # A tag (sha-<commit>) always means the same image, so a deployment can be reproduced exactly.
  image_tag_mutability = "IMMUTABLE"

  image_scanning_configuration {
    scan_on_push = true
  }

  encryption_configuration {
    encryption_type = "AES256"
  }
}

resource "aws_ecr_lifecycle_policy" "this" {
  for_each   = aws_ecr_repository.this
  repository = each.value.name

  policy = jsonencode({
    rules = [
      {
        rulePriority = 1
        description  = "Untagged images (leftovers of failed pushes) expire after a week"
        selection = {
          tagStatus   = "untagged"
          countType   = "sinceImagePushed"
          countUnit   = "days"
          countNumber = 7
        }
        action = { type = "expire" }
      },
      {
        rulePriority = 2
        description  = "Keep the newest ${var.keep_images} images"
        selection = {
          tagStatus   = "any"
          countType   = "imageCountMoreThan"
          countNumber = var.keep_images
        }
        action = { type = "expire" }
      },
    ]
  })
}

output "repository_urls" {
  description = "Repository URL by service."
  value       = { for k, r in aws_ecr_repository.this : k => r.repository_url }
}

output "repository_arns" {
  description = "Repository ARN by service."
  value       = { for k, r in aws_ecr_repository.this : k => r.arn }
}
