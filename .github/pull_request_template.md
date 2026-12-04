## Customer outcome

<!-- In one sentence, say who benefits and what they can now do or rely on. For infrastructure changes, explain the customer behavior they enable. -->

## How the change works

<!-- Replace this example with the actual components and calls in this PR. Label relevant decisions, retries or failure paths. Keep the flow left to right. -->

```mermaid
flowchart LR
    Worker["Allocation worker"] -->|Claim job| Queue["Allocation queue"]
    Worker -->|Record decision| Receipt["Reservation receipt"]
    Queue -->|Return due job| Worker
```

**Integration boundary** — <!-- Name the two sides, what crosses between them, and the contract a reviewer should check. -->

**Scope** — <!-- State what ships in this PR and link any follow-up work. -->

<!-- When adding a package under a grouping directory, add or update its parent README with a link and a one-line description. -->

## Verification

<!-- Give the exact command or CI run, environment and observed result. Include the failure or recovery case when it matters. Identify anything still unverified. -->

## Delivery

- Parent issue <!-- Link the feature or tracking issue. -->
- Sub-issues <!-- Use Closes #N for each issue this PR completes and Refs #N for related work. -->
- Milestone <!-- Link the milestone assigned to this PR. -->
- [Development board](https://github.com/users/imos64/projects/15/views/1) <!-- Add the PR to the project and set its current status. -->
