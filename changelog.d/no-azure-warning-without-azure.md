### Fixed

- **No more warning about `az` when you do not use Azure DevOps.** Settings → Health
  and `delta-agent doctor` look at the Azure CLI only when a project's remote is on
  Azure DevOps, and then also warn when it is not installed.
