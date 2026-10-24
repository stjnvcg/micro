# Infrastructure on AWS

Terraform for the `staging` environment in `eu-north-1`. It runs on the Free Tier plan of the new
AWS experience (every service used here is on its list of supported services; MSK is not, which is
why events travel over SNS and SQS).

```
 clients ──HTTPS──> API Gateway ──VPC link──> internal ALB ──> ECS Fargate ─┬─> RDS PostgreSQL
 (web, mobile)      JWT check, scopes,                          order        ├─> ElastiCache (Valkey)
                    throttling                                  inventory    ├─> SNS / SQS (+ DLQs)
                                                                notification └─> Secrets Manager
 Amazon Cognito ── issues the tokens
```

* **Entry point:** API Gateway terminates TLS, validates the Cognito token and the scope of each
  route, and throttles. Only declared routes exist; `/readyz` and the rest are not reachable.
  The load balancer is internal and the services check the token again.
* **Network:** two public subnets for the Fargate tasks (public IP for outbound traffic only, the
  security group admits nothing from the internet) and two private subnets with no route out for
  the database and the cache. There is no NAT gateway (about 33 USD a month saved).
* **Data:** one RDS instance, one database and one login role per service (the order service
  cannot connect to the inventory database). A one-off ECS task creates them; Terraform runs it.
* **Messaging:** topics, queues, dead-letter queues and subscriptions come from `topology.json`,
  which is generated from the Go code. CloudWatch alarms mail you when a dead-letter queue is not empty.
* **Identity:** Cognito user pool with hosted sign-in, clients `web`, `mobile` and `admin`
  (authorization code + PKCE) and optionally `service` (client credentials). Group `admin` marks
  the people who may manage stock.
* **Secrets:** one Secrets Manager secret per service; a service can read only its own.
* **Deploys:** Terraform creates the services with zero tasks. The release workflow ships images
  and starts them (`deploy/scripts/deploy.sh`) with credentials from GitHub's OpenID Connect, no
  access keys. That role can ship images and move the services, nothing else.

## What it costs

These are estimates for `eu-north-1`; check the AWS pricing pages and the Billing console. The
account has 100 USD of credits.

| Item | per month, if left running |
|---|---|
| Fargate, 3 tasks of 0.25 vCPU / 0.5 GB (on Spot) | 8–10 USD (regular Fargate: about 27) |
| Internal load balancer | 17–19 USD |
| RDS `db.t4g.micro`, 20 GB | 14–16 USD |
| ElastiCache `cache.t4g.micro` | 11–13 USD |
| Public IPv4 addresses of the 3 tasks | 11 USD |
| Secrets Manager (4 secrets), CloudWatch logs, API Gateway, SQS/SNS, Cognito (free up to 10,000 users) | 3–6 USD |
| **Total** | **about 65–75 USD** |

So the credits last about five weeks if everything stays on, and **a few hours of testing cost
well under 1 USD**. The sensible routine is: apply, test, destroy (`terraform destroy`; about
15 minutes to build up again). A budget alarm (`monthly_budget_usd`, default 60) mails you at 50 %,
80 % and when the forecast reaches 100 %.

## First time

You need: Terraform ≥ 1.10, the AWS CLI, and a signed-in profile (`aws login --profile micro`).
On Windows, Terraform runs one script through Git Bash; set `local_exec_interpreter` (see
`terraform.tfvars.example`).

```sh
cd deploy/terraform

# 1. The bucket for the Terraform state (once per account)
terraform -chdir=bootstrap init
terraform -chdir=bootstrap apply -var aws_profile=micro
terraform -chdir=bootstrap output -raw backend_config > envs/staging/backend.hcl

# 2. The environment
cd envs/staging
cp terraform.tfvars.example terraform.tfvars      # set alert_email, github_repository, aws_profile
terraform init -backend-config=backend.hcl
terraform plan                                    # read it: this is the moment to look at the bill
terraform apply
```

The apply takes about 15–20 minutes (RDS and ElastiCache are the slow ones). Confirm the e-mail
that AWS sends to `alert_email`, or the alarms cannot reach you.

### Connect the release pipeline

`terraform output github_environment_variables` lists the values. In the GitHub repository:

* **Settings → Environments → New environment** `staging`. Add **required reviewers** if every
  deployment should be approved.
* **Settings → Secrets and variables → Actions → Variables** (repository level; a job-level `if`
  cannot read environment variables): `AWS_DEPLOY_ROLE_ARN`, `AWS_REGION`, `ECS_CLUSTER`,
  `NAME_PREFIX`, `API_ENDPOINT`.

The next push to `main` publishes the images and, since `AWS_DEPLOY_ROLE_ARN` now exists, deploys them.
To redeploy without a code change (for example after `terraform apply` changed the settings of a
service), re-run the Release workflow.

### Create a user and call the API

`terraform output try_it` prints the commands. In short: create a user with
`aws cognito-idp admin-create-user`, add it to the `admin` group if it should manage stock, sign
in through the hosted pages (authorization code + PKCE) and use the access token as a bearer token.

## Changing things

* **The topology of messaging** is defined in `pkg/events/topology.go`. After a change run
  `go run ./pkg/cmd/topology > deploy/terraform/topology.json`; CI fails if the file is stale.
* **Settings of a service** (environment variables, secrets, sizes) live in `envs/staging/main.tf`.
  `terraform apply` creates a new task definition revision, and the next deployment picks it up.
* **Another environment:** copy `envs/staging` to `envs/production`, give it its own state key and
  turn on `deletion_protection`, regular Fargate (`use_fargate_spot = false`) and `db_multi_az`.
* **A domain name:** put a custom domain with an ACM certificate in front of API Gateway
  (`aws_apigatewayv2_domain_name`), and a certificate on the load balancer if the last hop inside
  the VPC should be encrypted too.

## Tearing down

```sh
cd deploy/terraform/envs/staging
terraform destroy
```

Everything is deleted, including the database (no final snapshot unless `deletion_protection` is
on) and the container images (`force_delete_repositories`). The state bucket created by
`bootstrap` stays; it costs next to nothing and has `prevent_destroy`.

## Known limits

* **No encryption of the last hop** inside the VPC (API Gateway → load balancer is plain HTTP). It
  never leaves the VPC, but it is not TLS.
* **Tasks have public IPs** so that no NAT gateway is needed. Their security group allows no
  inbound traffic except from the load balancer; they can only connect out on port 443.
* **No WAF:** it cannot be attached to an API Gateway HTTP API. Throttling limits abuse; put
  CloudFront with WAF in front if that is not enough.
* **A single database instance and cache node** (no standby), and Spot tasks that can be
  interrupted. Fine for staging, not for production.
* **Access tokens are not revocable** before they expire (5 minutes).
