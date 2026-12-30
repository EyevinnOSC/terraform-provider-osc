# A trust requires the audience of the workspace that holds it (the workspace of the
# OSC access token configured on the provider), and the platform refuses any other value.
# Your GitHub Actions workflow has to request the same audience.
variable "workspace_id" {
  type        = string
  description = "Id of the workspace that holds the trusts"
}

# Let the main branch of a GitHub repository deploy to OSC from GitHub Actions without
# a stored secret. The workflow exchanges its own OIDC identity token for a token that
# lives at most an hour (needs `permissions: id-token: write` in the workflow).
resource "osc_oidc_trust" "encore_deploy_ci" {
  name        = "encore-deploy-ci"
  description = "CI deploy for encore-deploy"
  issuer      = "https://token.actions.githubusercontent.com"
  audience    = "https://app.osaas.io/workspaces/${var.workspace_id}"
  subject     = "repo:AcmeCorp/encore-deploy:ref:refs/heads/main"

  # The policy of the tokens the trust mints. It is deny by default and may not grant
  # tokens:create. Changing it later keeps the same trust; it is replaced in place.
  policy = jsonencode({
    version = 1
    statements = [
      {
        actions   = ["myapps:read", "myapps:deploy"]
        resources = ["myapps/*"]
      }
    ]
  })
}

# Any branch of the repository, but only from the production environment, and for at
# most 15 minutes. A subject may have one `*`, after a non-empty prefix.
# issuer, audience, subject, claim_checks and max_ttl_seconds cannot be changed on the
# platform: changing one replaces the trust.
resource "osc_oidc_trust" "encore_deploy_production" {
  name            = "encore-deploy-production"
  description     = "Production deploys of encore-deploy"
  issuer          = "https://token.actions.githubusercontent.com"
  audience        = "https://app.osaas.io/workspaces/${var.workspace_id}"
  subject         = "repo:AcmeCorp/encore-deploy:*"
  max_ttl_seconds = 900

  claim_checks = {
    environment = "production"
  }

  policy = jsonencode({
    version = 1
    statements = [
      {
        actions   = ["myapps:read", "myapps:deploy"]
        resources = ["myapps/*"]
      }
    ]
  })
}

# Switch a trust off without deleting it. A disabled trust refuses new exchanges and the
# tokens it has minted are revoked.
resource "osc_oidc_trust" "paused" {
  name        = "paused-ci"
  description = "Paused while the pipeline is rebuilt"
  issuer      = "https://gitlab.com"
  audience    = "https://app.osaas.io/workspaces/${var.workspace_id}"
  subject     = "project_path:acme/app:ref_type:branch:ref:main"
  status      = "disabled"

  policy = jsonencode({
    version = 1
    statements = [
      {
        actions   = ["myapps:read"]
        resources = ["myapps/*"]
      }
    ]
  })
}
