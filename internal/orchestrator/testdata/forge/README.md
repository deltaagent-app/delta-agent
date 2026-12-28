# Forge REST fixtures

The pull-request tests replay these JSON bodies. Each follows the response
schema and field order of the provider's published API reference; no live
forge was contacted and no tenant data or credentials are recorded.

- `gitea/` — Gitea/Forgejo API v1 (the Forgejo API is the same at these
  routes), `swagger.v1.json` definitions `Repository` and `PullRequest`:
  - `repo.json`: `GET /repos/{owner}/{repo}`
  - `pull_created.json`: `POST /repos/{owner}/{repo}/pulls` (201)
  - `pulls_open.json`: `GET /repos/{owner}/{repo}/pulls?state=open`
- `bitbucket/` — Bitbucket Cloud REST 2.0 reference, `repository`,
  `pullrequest` and paginated `paginated_pullrequests` examples:
  - `repo.json`: `GET /2.0/repositories/{workspace}/{repo_slug}`
  - `pullrequest_created.json`: `POST .../pullrequests` (201)
  - `pullrequests_open.json`: `GET .../pullrequests?state=OPEN&q=...`

Names, ids, hashes and dates are test data. Two values are adversarial on
purpose: the created Gitea request's `html_url` points at another host (the
client builds the link itself), and each open list holds a request for the
same branch name from another fork ahead of the real one.
