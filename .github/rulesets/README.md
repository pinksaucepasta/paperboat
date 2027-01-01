# Rulesets

The branch and tag protection of this repository. GitHub does not read these files: after a change, apply them by hand
(`OWNER/REPO` is the repository; `ID` is from the first command).

```sh
gh api repos/OWNER/REPO/rulesets --jq '.[] | "\(.id) \(.name)"'
gh api -X PUT repos/OWNER/REPO/rulesets/ID --input .github/rulesets/main.json     # POST without /ID the first time
```

`actor_id` of a `RepositoryRole`: 2 is maintain, 5 is admin.
