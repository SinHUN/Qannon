# Qannon development principles

- Write source, UI copy, documentation, and commit messages in English.
- Treat every commit, its metadata, and the full history as publishable. Keep credentials, private URLs, deployment inventories, and local configuration out of Git. Review staged content and author metadata before committing. Create commits and remotes only when authorized.
- For commits on behalf of the maintainer, verify that both the author and committer use the maintainer's GitHub `noreply` identity.
- Keep GitHub Actions disabled on the public upstream and run checks locally or in a private CI environment. Keep private runners, credentials, and workflow entry points separate from the public repository.
- Keep Qannon a modular monolith with one deployment unit. Use the Go standard library first, TypeScript strict mode, and project-owned CSS. Add production dependencies only for concrete functionality and keep their versions reproducible.
- Make observation the default. Require explicit operator authorization for runtime mutations. Integrate with documented, accessible interfaces and verify their behavior before exposing it as supported. Avoid assumptions about MainNet. Introduce integration code when it supports a real operation.
- Identify every metric by its source and scope. Process, cgroup, VM, host, and node are different scopes. Handle absent, invalid, and unlimited readings explicitly. Keep fixtures in tests and hardware details in secondary views.
- Keep the UI focused on implemented operator tasks. Use typography, spacing, and restrained surfaces to establish hierarchy. Keep navigation keyboard-accessible and provide meaningful loading, failure, and stale-data states.
- Keep runtime permissions minimal. Avoid privileged mode, Docker socket access, broad host mounts, external telemetry, and runtime CDN dependencies. Serve UI and API on one origin, set HTTP limits, and default to loopback publication.
- Build and deploy separately. Keep the final image limited to runtime material. Use the same acceptance criteria for Docker Desktop and NAS deployments, and record which deployment paths and environments were verified.
- Run backend tests, explicit frontend type checking, dependency audits, and a container smoke test for relevant changes. Document how to reproduce the checks and call out any verification gaps.
