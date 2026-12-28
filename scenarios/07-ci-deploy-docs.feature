Feature: CI/CD workflows, Docker, backup scripts and documentation accuracy

  @bad @P0
  Scenario: Backup fails mid-copy or CI workflows run unpinned actions or concurrent publishes
    Given a backup failure after stopping the container, unpinned GitHub Actions, or overlapping master pushes
    When deploy/backup.sh runs or CI/publish workflows execute
    Then backup.sh always restarts the bot via trap and rotates space-safe paths, ci.yml pins every action SHA, and publish.yml serializes deploys with -race tests
    And invariant: backup failures never leave the bot stopped and concurrent pushes never roll production backward

  @bad @P0
  Scenario: Documentation drifts from code or omits YAML frontmatter closing delimiter
    Given specs in docs/llm/, README.md, CLAUDE.md, and env templates
    When docs/llm/validate.sh and shellcheck execute
    Then malformed frontmatter is caught as an error, zero broken links exist, and all specs match live code
    And invariant: docs/llm/validate.sh exits 0 with zero errors and zero stale specs

  @happy @P0
  Scenario: Hardened CI, Docker, scripts and synchronized docs pass all checks
    Given updated workflows, Dockerfile, backup/deploy scripts, env templates, and docs/llm/
    When docs/llm/validate.sh, shellcheck, gofmt, go vet, and go test -race run
    Then every check exits 0 with zero errors and zero shellcheck warnings
