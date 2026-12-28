# Jira Cloud REST v3 fixtures

The tests replay local JSON responses based on Atlassian's published
[enhanced search](https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issue-search/),
[issues and transitions](https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issues/)
and [issue comments](https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issue-comments/)
examples. `created.json` records the published 201 response. The comment record retains the example's timestamps and role
restriction. Names, bodies, project keys and pagination are test data.
The search pages exercise both timestamp formats and the comment pages
place an edit on an older comment. No tenant data or credentials are needed.
