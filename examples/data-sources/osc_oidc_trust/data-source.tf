# Look a trust up by name (or by id) to use its attributes elsewhere.
data "osc_oidc_trust" "deploy" {
  name = "encore-deploy-ci"
}

output "deploy_trust_status" {
  value = data.osc_oidc_trust.deploy.status
}
