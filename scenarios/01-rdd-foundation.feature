Feature: RDD foundation, repo hygiene and acceptance gates

  @bad @P0
  Scenario: Secret env file or local agent cache is exposed to git or Docker context
    Given the repository ignore files .gitignore and .dockerignore
    When an operator creates /env or .omp/jev/context files locally
    Then git status and Docker build context must ignore them
    And invariant: secrets in /env and local .omp caches never enter version control or image layers

  @bad @P0
  Scenario: Broken or incomplete RDD workspace fails deterministic validation
    Given an RDD workspace with missing TZ coverage, orphan contracts, or skipped RETRO gates
    When todo.py validate and todo.py audit-links are executed
    Then validation exits non-zero and blocks task closure
    And invariant: no task or wave closes while validator or link audit fails

  @happy @P0
  Scenario: Clean RDD workspace and final master merge pass all frozen gates
    Given all RDD files, contracts, tasks, and scenarios are synchronized with code and docs
    When todo.py validate, todo.py audit-links, go vet, go test -race, and docs/llm/validate.sh run
    Then every frozen verification command exits 0 with zero orphan directories or broken links
