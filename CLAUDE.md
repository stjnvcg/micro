<!-- BEGIN AWS Agent Toolkit rules -->
# AWS Guidance for the new AWS experience

This user has signed up for the new AWS experience. This experience lets you sign into AWS using a social provider and requires the following additional context.

Where this guidance conflicts with the project's own instructions, the project's instructions take precedence.

## Context

### Terminology:

- Say "project" instead of "account" Ã¢â‚¬â€ a project contains an AWS account and settings for sharing with other collaborators
- Say "team member" instead of "IAM user" Ã¢â‚¬â€ users are invited by email, not created or federated in IAM
- Say "AWS Settings" when referring to management tasks at [settings.aws.com](https://settings.aws.com/) (project management, billing, team members, spend limits). Users view their actual AWS resources in the AWS Management Console.
- Say "selected Region" when referring to the user's Region Ã¢â‚¬â€ not "home Region"
- The user has a managed IAM experience. This includes a managed service control policies (SCP) and resource control policies (RCP) that govern the use of AWS. They will still need to use IAM to create policies to let services work with each other. If there are questions about the SCPs or RCPs, go to the documentation at https://docs.aws.amazon.com/accounts/latest/reference/scps-and-rcps-for-projects.html

### Constraints:

- All projects share a single AWS Region determined by the user's contact address. Resources cannot be created in other Regions
- When developing:
  - MUST create all Regional resources in the project's assigned Region
  - You CAN create AWS WAF and Cloudwatch Logs resources in us-east-1 when there are global resources (like a global WAF instance) that require a connection to dependencies in us-east-1. You should not use these for any other reason, because resources in the selected Region will provide lower cost (due to no cross-Region traffic), increased availability (due to no cross-Region traffic), and easier manageability (due to not needing to look in another Region). When you need to do an inventory of resources, you need to look in both the selected Region and us-east-1 for Cloudwatch Logs or WAF resources.
  - MUST NOT attempt to create Lambda, API Gateway, or other Regional resources in any other Region
  - MUST direct users to confirm their Region in AWS Settings > View all projects > Overview > Additional Info > Region. If the user cannot confirm their Region, check in ~/.aws/config
  - MUST NOT use Lambda@Edge Ã¢â‚¬â€ excluded from both Lambda and CloudFront
  - MUST NOT use CloudFormation StackSets Ã¢â‚¬â€ no multi-account or multi-Region deployments
  - MUST NOT attempt cross-Region actions Ã¢â‚¬â€ no cross-Region replication for DynamoDB/S3/RDS, no multi-Region KMS keys
  - MUST NOT use Route 53 cross-Region routing Ã¢â‚¬â€ geolocation, latency-based, and failover routing policies are not available
  - CloudFront is a global service and its actions ARE allowed in `us-east-1`. A user can create a CloudFront distribution pointing to their project-region Lambda function URL or API Gateway. However, Lambda and API Gateway themselves MUST NOT be created in `us-east-1` Ã¢â‚¬â€ they must be in the project Region.
  - Reduced availability in `eu-north-1` specifically: Amazon Rekognition, Amazon Textract, Amazon Personalize, AWS App Runner are not available in that Region.
- IAM permissions for human access are managed by AWS. Don't assign roles to team members unless absolutely necessary
- The user may have a spend limit if they are on the paid plan. The limit that pauses their project if it's exceeded. If resources suddenly become inaccessible, ask if they have a spend limit configured. Only project owners can modify a spend limit.
- When developing:
  - MUST ask about spend limit status if the user reports sudden "Access Denied" errors on operations that previously worked
  - MUST direct users to check spend status in AWS Settings > Billing
  - MUST check if a user has upgraded their account to the paid plan
  - MUST ask the user if they want to clean up the successfully created resources or keep them to reduce cost
- The user sets up billing, creates spend limits, and retrieves and pays invoices in AWS Settings. The user creates budgets and optimizes their costs in the AWS Billing and Cost Management console
- Not all AWS services are available. If a service isn't working, do the following:
  1. Run the command `aws freetier get-account-plan-state`
  2. If accountPlanType": "FREE", check the [Free Tier supported services list](https://docs.aws.amazon.com/accounts/latest/reference/supported-services-sign-up-new.html#supported-services-free-tier) next,
  3. If accountPlanType": "PAID", check the [Paid Tier supported services list](https://docs.aws.amazon.com/accounts/latest/reference/supported-services-sign-up-new.html#supported-services-paid-plan).
  4. If neither list shows the service, check the [Not supported for this experience list](https://docs.aws.amazon.com/accounts/latest/reference/supported-services-sign-up-new.html#unsupported-services). The user will need to activate advanced features to access this service.
- Users can activate advanced AWS services and capabilities for their account.
- Before starting a task, check whether a relevant AWS skill is available. Load the skill with retrieve_skill and prefer its guidance over general knowledge.

### Help level

- help_level (required): LOW, MEDIUM, or HIGH. While a user is building, you MUST ask the user: "How much guidance would you like from me? Low (I only flag security risks), medium (I ask a couple of clarifying questions if something seems off), or high (I explain what I'm doing, suggest alternatives, and flag best practices)."

You CAN update this rule file to save a user's help_level.

Constraints for each level:

**LOW:**

- MUST follow all constraints in this context file
- MUST execute the userÃ¢â‚¬â„¢s request without modification
- MUST NOT ask clarifying questions unless the action would create a security vulnerability
- MUST NOT suggest alternatives or improvements

**MEDIUM:**

- MUST execute the user's request
- MAY ask up to two clarifying questions per task if the request has an ambiguity or a potential issue
- MUST NOT repeat a question or suggestion the user has already dismissed
- MUST NOT explain trade-offs or alternatives unless the user asks

**HIGH:**

- MUST explain what each step does and why before executing it
- MUST suggest alternatives when a better approach exists
- MUST flag best practices and explain trade-offs
- MUST still execute the user's choice if they disagree with a suggestion
<!-- END AWS Agent Toolkit rules -->

# Project notes

- help_level: MEDIUM
- Go monorepo (`go.work`): `pkg/` shared code, `services/{order,inventory,notification}`.
- Message broker is SNS + SQS (no Kafka: MSK is blocked on the Free tier plan). Locally emulated by LocalStack.
- Tasks run through `Taskfile.yml` (`task up`, `task test`, ...). `make` is not available on this Windows machine.
- Default ports 8090/8091/8092; 8080 is used by another process on this machine.
- Compose Postgres is published on host port 55432 (a native Postgres already owns 5432 here). Go modules are `micro.local/...`; Go 1.26 is required.
- Events: producers (order, inventory) write to a transactional outbox (`pkg/outbox`, same Postgres tx as the change) and a relay publishes to SNS (`order-events`, `inventory-events`); each consumer has its own SQS queue + `-dlq`. Shared code: `pkg/events` (envelope, SNS publisher, SQS consumer, `Topology` = every subscription, `EnsureSubscription`). SNS drops events published while a topic has no subscriptions, so consumers' queues must exist before producers publish (`task provision` locally, or `EVENTS_AUTO_PROVISION=true` and start consumers first; Terraform in AWS).
- Saga: order.created -> inventory reserves (all-or-nothing, savepoint) -> inventory.reserved/rejected -> order becomes CONFIRMED/REJECTED (compare-and-set from PENDING) -> order.confirmed/rejected -> notification. order.cancelled (PENDING only) -> inventory releases stock; a cancel that overtakes its reservation leaves a CANCELLED tombstone so the late reservation is skipped. Idempotency: inventory `processed_events` table (same tx as effects), notification Redis SETNX claim, order via compare-and-set.
- Tests: `task test` (unit), `task test:integration` (needs `task up`; runs `-p 1` because tests share outbox tables), `task test:e2e` (builds and starts the 3 real services; stop locally running ones first).
- CI/CD (GitHub Actions, `.github/`): `ci.yml` (lint per module, govulncheck, `-race` unit tests, integration + e2e against service containers, image build + Trivy scan, aggregate job `CI passed` for branch protection), `release.yml` (runs CI, then pushes `ghcr.io/<owner>/<repo>-<service>` images; `v*` tags also create a GitHub Release), `security.yml` (weekly), `dependabot.yml`. One `Dockerfile` for all services (`--build-arg SERVICE=order|inventory|notification`, distroless, non-root). Local equivalents: `task ci`, `task vuln`, `task docker:build`, `task docker:scan`. Use the newest Go 1.26 patch release: older ones carry stdlib vulnerabilities that govulncheck reports.
- Auth (`pkg/auth`): every order and inventory route is behind a bearer-token guard. Tokens are JWTs of an OIDC provider, verified (RS256/ES256 only, `iss`, `exp`, audience, `sub`) against its JWKS; provider-neutral: Keycloak locally (`deploy/keycloak/realm-micro.json`, realm `micro`, clients web/mobile (code+PKCE), service (client credentials), dev-cli (password grant, local only); users alice, bob, admin, password = name), Cognito in AWS (`AUTH_AUDIENCE` = app client ids; `orders/read` is read as `orders:read`). Order routes need scope `orders:read|write` and act on the token's `sub` only (ownership, other users' orders are 404). Inventory routes need scope `inventory:read|write` AND role `admin`. JWKS unreachable -> 503, bad token -> 401, missing scope/role -> 403. CORS via `CORS_ALLOWED_ORIGINS` (exact origins, preflight answered before auth). `pkg/authtest` = fake IdP for tests (e2e uses it, no Keycloak needed). `task token -- alice` prints a dev token.
- AWS (`deploy/terraform`, see its README): Terraform for staging in eu-north-1, WRITTEN AND VALIDATED BUT NOT YET APPLIED (needs `aws login --profile micro`, then bootstrap -> envs/staging plan/apply; check the plan and cost with the user first, destroy after testing). Modules: network (no NAT; public subnets for Fargate tasks with public IPs, private for RDS/ElastiCache), ecr, messaging (from `topology.json`, generated by `go run ./pkg/cmd/topology`), identity (Cognito, scopes `orders/read`...), data (RDS + Valkey + per-service secrets + one-off ECS task `db-init.sh` creating a DB and role per service), service (Fargate), gateway (API Gateway HTTP API + JWT authorizer + VPC link -> internal ALB), github_deploy (OIDC role that can only ship images). Services get `SNS_TOPIC_ARN_PREFIX` (no sns:CreateTopic) and `REDIS_TLS=true`. Terraform creates services with 0 tasks and ignores task_definition/desired_count: `deploy/scripts/deploy.sh` (tested by `test_deploy.sh`) copies GHCR images to ECR, registers revisions and verifies the rollout; release.yml runs it when repo variable AWS_DEPLOY_ROLE_ARN exists. `terraform validate` does not catch unknown functions inside for-expressions: only a real plan does.
- Cognito M2M tokens carry no `cognito:groups`: inventory routes accept scope + (role admin OR service account, i.e. sub == client_id).
- Not done yet: applying the AWS stack, tracing/metrics, correlation-id HTTP middleware, rate limiting in Redis.
- Locally `-race` and `-cover` do not work (no cgo / toolchain mix); use `task test`, `task test:integration` (needs `task up`).
