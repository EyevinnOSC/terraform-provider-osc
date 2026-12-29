## 1.10.0 (2026-12-29)

SECURITY:
- `osc_secret` reported success when OSC refused to store or delete a secret (for example 401, 403 or 500), in every version up to and including 1.9.0. A rotation could leave the old value in use, and a `terraform destroy`, a service removed from `service_ids` or a changed `secret_name` could leave the secret stored. Both now fail the apply.
- With `create_before_destroy`, set on the resource or inherited from a dependent one, replacing an `osc_secret` under the same name (for example after changing `secret_value` or `service_ids`) deleted the secret it had just written. The apply reported success. If you use it, check that your secrets exist.
- Upgrading does not remove secrets that are already left behind. For each service you have used with `osc_secret`, list the names with `GET https://deploy.svc.prod.osaas.io/mysecrets/{serviceId}` (header `x-pat-jwt: Bearer <personal access token>`; values are masked), compare them with the secrets you still use, and delete the rest with `DELETE https://deploy.svc.prod.osaas.io/mysecrets/{serviceId}/{secretName}`, sent without a `Content-Type` header. The list also holds secrets created elsewhere, including those `osc_instance` creates for sensitive parameters, so delete only names you know are stale. Rotate any value you believed had been replaced or removed, if it may have been exposed.

BEHAVIOUR CHANGES:
- `osc_secret`: a change of `secret_value` or `service_ids` updates the secret in place instead of replacing it. A change of `secret_name` still replaces it.
- `osc_secret` checks on refresh that each service still has a secret of that name, and plans to write it again where it is missing. A changed value is not detected. A token without permission to list secrets gets a warning instead; any other failure to list them fails the plan. Where only some services lack it, writing it again is an update and triggers `replace_triggered_by` on an instance that follows the secret. Where all of them lack it, it is a create and does not.
- Destroying an `osc_secret` now needs permission to delete secrets.

## 1.9.0 (2026-12-21)

FEATURES:
- `osc_my_app.github_connection` clones the repository through a GitHub connection, the OSC GitHub App installed on the account or organisation, instead of `git_token` or `git_credential`. The platform mints a short-lived token for each clone, so no token passes through Terraform or needs rotating. It is set at creation, changed in place (`PATCH /myapps/{id}/git-token` with `gitToken: null`), read back on refresh so a change made elsewhere shows as drift, and imported. It conflicts with `git_token` and `git_credential`.

## 1.8.0 (2026-12-12)

FEATURES:
- New resource and data source `osc_oidc_trust` (ADR-0075 T5) manage an OIDC trust: identities from an OIDC issuer, for a given subject, may exchange their identity token for a short-lived fine-grained token with the trust's policy, so CI needs no stored secret. `name`, `description`, `status` and `policy` change in place (the policy through the policy endpoint, guarded by `policy_version`); `issuer`, `audience`, `subject`, `claim_checks` and `max_ttl_seconds` are immutable on the platform and replace the trust. `description` is required because the platform requires it. The data source reads a trust by `id` or `name`.

## 1.7.0 (2026-11-27)

BREAKING CHANGES:
- `osc_instance` for `valkey-io-valkey` generates a password when an instance is created or replaced without a `Password` in `parameters` or `sensitive_parameters`. The password is stored as a secret and in state (`sensitive_parameters["Password"]`). Consumers of such an instance must pass the password on, e.g. in the connection URL (`redis://:<password>@host:port`). Existing password-less instances are not changed by this release.

FEATURES:
- New resource `osc_access_token` (ADR-0068 T10) manages a fine-grained access token for the workspace, created from a `template` or an explicit `policy`. The token value is returned by the platform once and kept in the state as a sensitive attribute. A change of `policy`, name, description, status or enforcement is made in place and keeps the token value; a change of `template` or `expires_in_days` replaces the token. An imported token has `template` and `expires_in_days` null, so describe it with `policy` only. An expired token stays readable and the plan shows no change; rotate it with `terraform apply -replace`.

## 1.6.1 (2026-10-30)

SECURITY:
- Update gRPC to 1.85.0, golang.org/x/net to 0.62.0, golang.org/x/text to 0.43.0 and documentation tooling's golang.org/x/crypto to 0.58.0, together with required transitive dependencies. Build with Go 1.26.10. The provider passes govulncheck with no vulnerabilities found.

RELEASE NOTES:
- Includes the private-network features and stale-suspension fix described below. The v1.6.0 tag was created, but its publication was cancelled before release assets were published when dependency advisories were identified. Use 1.6.1.

## 1.6.0 (2026-10-30)

FEATURES:
- `osc_instance.public_access` sets network exposure at creation. Set it to `false` for cluster-only access. Read and import preserve the observed setting; omitting it uses OSC's creation default and does not make an imported private instance public. `internal_host` exposes the cluster-internal DNS name without a port.
- Network exposure is verified after creation and during refresh. Missing or malformed exposure information fails verification for managed settings. Older services without the endpoint remain supported when exposure has not been configured or observed.

LIMITATIONS:
- Changing an existing instance's exposure is rejected at plan and apply time. Change exposure through OSC and refresh state; the provider never replaces an instance for this setting.

BUG FIXES:
- Creating an instance clears a stale suspension record for the same name, so a record from an earlier instance cannot exempt the new instance from suspension (#40).

VALIDATION:
- Private PostgreSQL creation, authenticated internal DNS connectivity, no-change plans, import without an exposure setting, refresh, exposure-change refusal and cleanup verified in a temporary OSC environment using synthetic data.

## 1.5.0 (2026-10-13)

FEATURES:
- New resource `osc_cdn_site` puts OSC's CDN in front of a service instance, a My App or a My Page and serves it at `cdn_url`. Set exactly one origin: `service_id` and `instance_name` (only services on the platform's allowlist, today `minio-minio`, whose public-read buckets are accelerated), `app_id`, or `page_id` (not a page behind basic auth). Creating waits until the site is active, about two minutes; `cdn_url` is the vendor's host while the site provisions and its own `<id>.cdn.osaas.io` once it is done, which the next refresh reads. A site the platform has suspended plans as a change and is resumed in place. Destroying waits until the site is gone, since OSC refuses a new site for the same origin while the old one exists, so a replacement does not fail. Every origin attribute replaces the site. It requires the PROFESSIONAL plan, and a workspace the CDN is not open to fails the apply with OSC's reason. Import it by site id.

## 1.4.0 (2026-10-01)

FEATURES:
- New resource `osc_backup_schedule` schedules backups of a database instance: `enabled` (default true), `schedule` as a five-field cron expression in UTC (default `0 2 * * *`) and `retention_days` (default 30), with `last_backup_at`, `last_attempt_at`, `last_error` and `credential_status` read from OSC. Supported services are `birme-osc-postgresql`, `linuxserver-docker-mariadb`, `valkey-io-valkey`, `clickhouse-clickhouse`, `apache-couchdb` and `go-gitea-gitea`, and scheduled backups require a paid plan; a free plan fails the apply with the reason OSC gives. OSC stores any schedule without checking it and takes no backups on one it cannot run, so schedules are checked at plan time: five fields of numbers, `*`, ranges, lists and steps. It also accepts a schedule for an instance that does not exist and has no way to remove one, so creating a schedule checks that the instance exists first. OSC cannot remove a schedule, so destroying the resource turns scheduled backups off and keeps the schedule, the retention and every backup. Import it as `service_id/instance_name` or with an identity.
- New data source `osc_backups` lists the backups of a database instance, newest first, with name, status, creation time, source and error, to name a backup in a restore. OSC reports some finished backups with the Kubernetes job conditions `SuccessCriteriaMet` and `FailureTarget`; they are shown as `Complete` and `Failed`.

## 1.3.0 (2026-09-30)

FEATURES:
- `tags` on `osc_instance`, `osc_my_app` and `osc_my_page`. A project in OSC is a tag: give every resource in a project the same tag to group them. When `tags` is set, Terraform owns all of the resource's tags: a refresh reads them, tags added elsewhere show up in the plan and are removed, and `tags = []` removes them all. When it is unset, Terraform leaves the tags alone. Tags are validated at plan time: at most 20, 1-64 characters each, without leading or trailing whitespace, and no two that differ only in case, since OSC trims tags and treats such tags as one. Changing only the tags does not restart an instance or an app, and a suspended instance can be tagged without being resumed. Importing a resource reads its tags.
- Destroying an instance, app or page also removes its tags. OSC keeps the tags of a deleted instance, and an instance created later with the same name would carry them.
- New data source `osc_resource_tags` lists the tagged resources of the workspace, filtered by `tag` and `resource_type`, and every tag in the workspace with the number of resources carrying it.

BUG FIXES:
- Importing an `osc_instance` no longer records options that were never set. OSC stores them as the string `"undefined"`, and import copied them into `parameters` (for example `Password = "undefined"` on a valkey instance), so a configuration without them planned an update to remove them, which the service rejected. They are now left out, and an imported instance plans no changes.

## 1.2.1 (2026-09-30)

BUG FIXES:
- `osc_instance` finds a suspended instance when the workspace has no subscription to its service. OSC drops the subscription while every instance of a service is suspended, and the provider took no subscription to mean no instance: a refresh removed the suspended instance from state, so the next plan created it again, and importing it failed with "not subscribed". Now refresh keeps it with `suspended = true`, import reads it with the service's options from the catalog mirror, and destroy discards its suspended record and deletes its secrets.

## 1.2.0 (2026-09-29)

FEATURES:
- `osc_instance` understands suspended instances. When OSC suspends an instance, either because an application asked it to or because the platform did, it is removed from the service's instance list. A refresh took that to mean the instance was deleted, and the next plan recreated it. Now the instance stays in state with `suspended = true` and keeps its `url` and other attributes, so resources that depend on them do not change.
- `osc_instance.allow_suspend`: with it set, a suspended instance plans no changes. Without it, the plan resumes the instance in place. A change to the parameters of a suspended instance resumes it, applies the change and leaves it running, since OSC cannot change a suspended instance. Updates are applied again if OSC restores the kept parameters over them while it finishes resuming. `allow_suspend` warns for services that keep data on a volume, which suspending deletes.
- Creating an instance whose name is taken by a suspended instance fails with an import hint instead of a conflict. Suspended instances can be imported. Destroying an instance also discards its suspended record. Calls that change the tenant's suspended instances are made one at a time, since OSC loses records when they overlap. A resume call is waited for up to five minutes instead of 60 seconds, since one abandoned while it runs leaves the instance running but still listed as suspended.

## 1.1.4 (2026-09-29)

BUG FIXES:
- `osc_instance` stores the values of `sensitive_parameters` in OSC service secrets and passes the instance `{{secrets.<name>}}` references, the way the OSC CLIs do. Before, they were sent as plain instance options, so the service API returned passwords, tokens and URLs with credentials in plain text to anyone with access to the workspace. `secret_names` shows which secret holds each parameter. The provider updates a secret when its value changes and restarts the instance so it reads the new value. It deletes secrets that are no longer used, and deletes all of an instance's secrets when the instance is deleted. A value that already is a `{{secrets.<name>}}` reference is passed on as it is.

UPGRADE NOTES:
- After upgrading, `terraform plan` shows an in-place update for every `osc_instance` with `sensitive_parameters`. Applying it moves the values into secrets and updates the instance in place, with a restart where the service supports it. It never replaces the instance. If a service does not support in-place updates, the apply fails and the instance is left as it is. Set `sensitive_parameters_as_secrets = false` for a service that does not resolve secret references; its values then stay in plain text.
- OSC does not return secret values, so a secret changed outside Terraform is not detected. An instance option changed from its secret reference to something else is detected, and the next plan updates it back.

## 1.1.3 (2026-09-28)

BUG FIXES:
- A refresh no longer drops a resource from state because OSC failed to answer. A resource counts as deleted only when the API says it does not exist on every one of four reads over about 15 seconds; a 401, a 5xx, an HTML page, a timeout, or a 404 for a route the API does not serve now fails the plan instead of planning to recreate the resource. This applies to every resource. Before, a flaky OSC API could make a plan propose recreating a parameter store and all its parameters, or a My App in the middle of a rebuild.
- `osc_my_app` waits up to 90 seconds for a `failed` build status to turn `running` before failing the apply, and waits through failing status requests the same way. OSC can report a build that succeeds as failed for a while, and failing the apply tainted the app.
- `osc_parameter_store` waits until the store's config API answers before create returns, and `osc_parameter` retries while the store answers 404 for its routes (`Route POST:/api/v1/config not found`), as a store that has just started does.
- `osc_instance` retries creation for up to 3 minutes while the service cannot be reached (connection or TLS errors, 502/503/504, `ORCHESTRATOR_UNAVAILABLE`), and only lists the service's accepted parameters when the service actually rejected the request.

## 1.1.2 (2026-09-24)

BUG FIXES:
- `osc_my_app` waits through the app being missing for up to a minute while a rebuild recreates its instance, instead of failing the apply.

## 1.1.1 (2026-09-24)

DOCUMENTATION:
- The provider overview page lists `osc_mailbox` and shows how to send mail from a My App through it.

## 1.1.0 (2026-09-24)

FEATURES:
- `osc_my_app` resource: a My App built from a git repository and run on Web Runner. Manages the runtime, repository, `source_ref`, `sub_path`, git credentials (`git_token`, or a stored `git_credential` by name), the parameter store binding and high availability, each changed in place where the platform allows it. `rebuild_trigger` rebuilds the app from CI, and apply waits for the build and fails if it fails. Exposes `url`, `managed_domain` and `domain_service_id`. Importable by app id.
- `osc_my_page` resource: a My Page static site, with its custom domain and basic auth. Files stay with CI. Importable by name.
- `osc_domain` resource: a custom domain mapped to a service instance or a My App, with an optional origin path. Importable as `<service_id>/<instance_name>/<domain>`.
- `osc_parameter_store` resource: a parameter store created by the platform with its encryption and API keys, waiting until its API answers over HTTPS. Importable by name.
- `osc_parameter` resource: one plain (`value`) or secret (`secret_value`) value in a parameter store. Secrets are read back in plain text with the store's API key, so drift is detected. Importable as `<parameter_store>/<key>`.
- `osc_mailbox` resource: the workspace mailbox, `{tenantId}@users.osaas.io`, which is how a My App sends mail on OSC. Exposes the SMTP and IMAP hosts, ports and encryption for wiring into `osc_parameter`; a changed `password` is set in place. A workspace has one mailbox, so creating a second fails with an import hint, and any id imports it.

BUG FIXES:
- Requests without a body no longer send `Content-Type: application/json`, which Fastify based OSC APIs reject.

## 1.0.0 (2026-09-21)

FEATURES:
- `osc_instance` resource: manages an instance of any OSC catalog service. Parameters are validated against the catalog at plan time, changes are applied in place, state is refreshed from the service (drift and out-of-band deletion are detected), and existing instances can be imported as `<service_id>/<name>`.
- The provider overview page on the Terraform Registry is now a complete guide to writing a configuration: concepts, authentication, how to find service ids and parameter schemas, wiring instances together, secrets, plan diagnostics and lifecycle. Written for people and coding agents and kept generic so it does not change as the catalog does.
- `osc_instance.use_latest` provisions an instance from the latest built image instead of the stable release, for testing pre-release builds.
- `osc_service` data source: exposes a service's parameter schema. `subscribe = true` subscribes the workspace to the service first. Unsubscribed services are served from the catalog mirror, with `subscribed` telling which.
- Catalog mirror `catalog/services.json` and a generated guide page per service on the registry, refreshed weekly by the `catalog-sync` workflow (`make catalog`). The provider validates against the mirror at plan time for services the workspace has not subscribed to, and unknown service ids get suggestions from the whole catalog.
- Example `examples/open-live`: CouchDB, Open Live and Open Live Studio with secrets, as a complete stack.
- Provider `pat` is now optional. The token is resolved from `pat`, then `OSC_ACCESS_TOKEN`, then the token saved by `osc login`. Expired tokens are rejected with a clear message.
- `osc_workspace` data source: reports the workspace, user and token type of the current token.
- Provider `workspace` attribute, with `OSC_WORKSPACE` fallback: the provider refuses to run if the token belongs to a different workspace, and warns which workspace the token targets when neither is set.
- `osc_instance` list resource: `terraform query -generate-config-out=generated.tf` (Terraform 1.14+) discovers every instance in the workspace and generates `import` and `osc_instance` blocks for them. `osc_instance` now has a resource identity (`service_id`, `name`) and can be imported by identity.
- Importing an `osc_instance` reads its parameters from OSC into `parameters` and `sensitive_parameters`, so `terraform plan -generate-config-out` produces a complete resource block instead of `parameters = null`.
- `osc_instance.sensitive_parameters` keeps the values in state when the configuration leaves it unset, so imported and generated configurations keep their passwords without writing them to a file. Set it to `{}` to remove all sensitive parameters.

BUG FIXES:
- `osc_secret.ref` rendered the name with quotes. Changes to `osc_secret` now replace the secret instead of being silently ignored, and `secret_value` is marked sensitive.

BREAKING CHANGES:
- Per-service resources no longer exist; see REMOVED.

REMOVED:
- All generated per-service resources (`osc_valkey_io_valkey`, `osc_encore`, ...), the generator that produced them (`template/`) and the weekly regeneration workflow. Migrate with `terraform state rm` and `terraform import osc_instance.<name> <service_id>/<instance name>`; the running instances are untouched.

## 0.1.0 (First Release)

FEATURES:
- Encore Resource
- Valkey Resource
- Encore Callback Listener Resource
- Encore Transfer Resource
- Secret Resource
