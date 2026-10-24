terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }
}

variable "topology" {
  description = "Contents of topology.json, generated from the Go code by `go run ./pkg/cmd/topology`."
  type = object({
    topics = list(string)
    subscriptions = list(object({
      topic = string
      queue = string
    }))
    max_receive_count          = number
    visibility_timeout_seconds = number
  })
}

variable "alerts_topic_arn" {
  description = "SNS topic that is told when a dead-letter queue is not empty."
  type        = string
}

variable "name_prefix" {
  description = "Prefix of the alarm names."
  type        = string
}

# Messages that no handler could process in max_receive_count attempts end up here. A fortnight
# is the longest SQS keeps them, which leaves time to find out why.
locals {
  dlq_retention_seconds   = 14 * 24 * 3600
  queue_retention_seconds = 4 * 24 * 3600
  queues                  = { for s in var.topology.subscriptions : s.queue => s }
}

resource "aws_sns_topic" "this" {
  for_each = toset(var.topology.topics)
  name     = each.key
}

resource "aws_sqs_queue" "dlq" {
  for_each = local.queues

  name                      = "${each.key}-dlq"
  message_retention_seconds = local.dlq_retention_seconds
  sqs_managed_sse_enabled   = true
}

resource "aws_sqs_queue" "this" {
  for_each = local.queues

  name                       = each.key
  visibility_timeout_seconds = var.topology.visibility_timeout_seconds
  message_retention_seconds  = local.queue_retention_seconds
  receive_wait_time_seconds  = 20 # long polling, as the consumer does
  sqs_managed_sse_enabled    = true

  redrive_policy = jsonencode({
    deadLetterTargetArn = aws_sqs_queue.dlq[each.key].arn
    maxReceiveCount     = var.topology.max_receive_count
  })
}

# Only the subscribed topic may send to a queue.
resource "aws_sqs_queue_policy" "this" {
  for_each  = local.queues
  queue_url = aws_sqs_queue.this[each.key].id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "AllowTopic"
      Effect    = "Allow"
      Principal = { Service = "sns.amazonaws.com" }
      Action    = "sqs:SendMessage"
      Resource  = aws_sqs_queue.this[each.key].arn
      Condition = { ArnEquals = { "aws:SourceArn" = aws_sns_topic.this[each.value.topic].arn } }
    }]
  })
}

# Raw delivery: the queue body is the event envelope itself, not an SNS notification wrapper.
resource "aws_sns_topic_subscription" "this" {
  for_each = local.queues

  topic_arn            = aws_sns_topic.this[each.value.topic].arn
  protocol             = "sqs"
  endpoint             = aws_sqs_queue.this[each.key].arn
  raw_message_delivery = true

  depends_on = [aws_sqs_queue_policy.this]
}

# A message in a dead-letter queue is an event that was lost to the business: tell someone.
resource "aws_cloudwatch_metric_alarm" "dlq_not_empty" {
  for_each = local.queues

  alarm_name          = "${var.name_prefix}-${each.key}-dlq-not-empty"
  alarm_description   = "Messages in the dead-letter queue of ${each.key}: events could not be processed."
  namespace           = "AWS/SQS"
  metric_name         = "ApproximateNumberOfMessagesVisible"
  dimensions          = { QueueName = aws_sqs_queue.dlq[each.key].name }
  statistic           = "Maximum"
  period              = 300
  evaluation_periods  = 1
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [var.alerts_topic_arn]
}

output "topic_arns" {
  description = "SNS topic ARN by topic name."
  value       = { for k, t in aws_sns_topic.this : k => t.arn }
}

output "queue_arns" {
  description = "SQS queue ARN by queue name."
  value       = { for k, q in aws_sqs_queue.this : k => q.arn }
}
