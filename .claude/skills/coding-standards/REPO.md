# sp-golang-sdk: repo rules for coding-standards

These win over the shared `SKILL.md`.
- This is a library, not a service: the HTTP and storage layering rules apply only where they fit. One `Client` holds sub-services. Every call takes a `context.Context`, and every error is typed so callers can branch on it.
