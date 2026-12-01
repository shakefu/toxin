# Changelog
All notable changes to this project will be documented in this file. See [conventional commits](https://www.conventionalcommits.org/) for commit guidelines.

- - -
## v0.5.0 - 2026-12-01
#### Features
- retry failed etcd loads and resync re-created watches - (32ea220) - Jacob Alheid, *Claude Fable 5.2*
- add Lookup and OnChange for use as a dynamic config source - (db23693) - Jacob Alheid, *Claude Fable 5.2*

- - -

## v0.4.0 - 2026-11-30
#### Features
- add JSON configuration-file sources - (8753d71) - Jacob Alheid, *Claude Fable 5.1*
#### Bug Fixes
- preserve shadowed backing settings and stage disk-cache parent - (850156c) - Jacob Alheid
- keep FileCacheOnly offline and explicit overrides across dir deletes - (71c6c03) - Jacob Alheid, *Claude Haiku 5.5*
- preserve explicit overrides across config-file reloads - (d9148ae) - Jacob Alheid, *Claude Haiku 5.5*
- harden JSON config-file sources - (6fe830b) - Jacob Alheid, *Claude Haiku 5.5*
#### Documentation
- (**spec**) reconcile Config.Clear empty-namespace rule with config files - (8d0485b) - Jacob Alheid

- - -

## v0.3.1 - 2026-11-30
#### Bug Fixes
- (**api**) propagate inherit-key and parent lookup errors without caching default - (973c286) - Jacob Alheid
- (**api**) keep inheritance enabled when the breaker skips the inherit read - (f032735) - Jacob Alheid, *Claude Haiku 5.5*
- (**api**) return default on etcd read failure and fast-fail unreachable calls - (297e02f) - Jacob Alheid, *Claude Fable 5.1*
- (**etcd**) close the breaker when the cluster answers a cancelled call - (a35aae7) - Jacob Alheid, *Claude Haiku 5.5*
- (**etcd**) mark breaker-skipped calls so inheritance retries - (93d5dc3) - Jacob Alheid, *Claude Haiku 5.5*

- - -

## v0.3.0 - 2026-11-30
#### Features
- add WithEnv opt-out, route etcd client logs, and validate incomplete auth - (99aa7d0) - Jacob Alheid, *Claude Fable 5.1*
#### Bug Fixes
- (**etcd**) reject incomplete client TLS pairs and scope env opt-out docs - (f6eb23b) - Jacob Alheid
- enforce strict TLS file validation and scope proxy/credential rules - (25ef0a0) - Jacob Alheid, *Claude Haiku 5.5*
#### Documentation
- (**spec**) clarify lone TLS file warning condition - (560d602) - Jacob Alheid, *Claude Haiku 5.5*

- - -

## v0.2.1 - 2026-11-30
#### Bug Fixes
- (**api**) allow cache-only and no-etcd Clear without WithAllowClear - (5dfeeef) - Jacob Alheid, *Claude Fable 5.1*
#### Tests
- (**api**) prove cache-only Clear skips etcd and prevent cache masking - (20f10cc) - Jacob Alheid
- (**api**) prove rejected guarded Clear leaves etcd and cache intact - (aa9e24f) - Jacob Alheid, *Claude Haiku 5.5*

- - -

## v0.2.0 - 2026-11-28
#### Features
- <span style="background-color: #d73a49; color: white; padding: 2px 6px; border-radius: 3px; font-weight: bold; font-size: 0.85em;">BREAKING</span>address optional-etcd review findings - (3f925b4) - Jacob Alheid
#### Bug Fixes
- preserve child writes during inherited reads - (0053d00) - Jacob Alheid
- make etcd optional for library configuration - (458e71b) - Jacob Alheid
#### Documentation
- drop the stale no-release-tag note - (6e4e14b) - Jacob Alheid
#### Tests
- bound FIFO race cleanup - (b9b3cc8) - Jacob Alheid
- enforce inherited-read race ordering - (a882acd) - Jacob Alheid
#### Miscellaneous Chores
- (**deps**) pin yass to 0.13.3 - (23fa49d) - Jacob Alheid, *Claude Opus 5.5*

- - -

## v0.1.1 - 2026-11-14
#### Bug Fixes
- (**deps**) bump go.opentelemetry.io/otel to v1.47.0 - (0df9398) - Jacob Alheid
- (**deps**) bump klauspost/compress to v1.20.2 for GO-2026-6865 - (a9c680d) - Jacob Alheid
- make mise the whole bootstrap toolchain ahead of go and docker - (0ee42be) - Jacob Alheid
- merge the pre-commit stub into toxin's workflow by step name - (2912aa7) - Jacob Alheid
- install govulncheck ahead of the managed pre-commit run - (49cffce) - Jacob Alheid
- keep the merged pre-commit config a fixed point across applies - (bb431f2) - Jacob Alheid
- track the script/.test drop-ins ignored by the *.test pattern - (1ee2f9f) - Jacob Alheid
#### Documentation
- migrate design types to the yass 0.11 vocabulary - (297083c) - Jacob Alheid
- document the devops machinery in README and AGENTS.md - (3f30051) - Jacob Alheid
#### Tests
- (**api**) cover WithInheritKey - (8fcb767) - Jacob Alheid
#### Continuous Integration
- move govulncheck into the mise bundle - (11cb26b) - Jacob Alheid
- install the whole toolchain from the cached mise bundle - (c878e23) - Jacob Alheid
- own the pre-commit workflow so the Go steps precede prek - (51d1e50) - Jacob Alheid
- layer the Go toolchain into the managed pre-commit workflow - (2083c3d) - Jacob Alheid
- check the PR commit range while the repo has no tags - (c6b4b04) - Jacob Alheid
- add CI, conventional-commits and cocogitto release workflows - (0da9e33) - Jacob Alheid
#### Refactoring
- (**api**) remove the unused Prefix accessor - (384fc71) - Jacob Alheid
- (**api**) export ErrNoSetting and match it with errors.Is - (8250e3c) - Jacob Alheid
#### Miscellaneous Chores
- consume the common-repo upstreams via common-repo - (46c33fc) - Jacob Alheid
- add pre-commit, markdownlint and the pinned Go toolchain - (a485f72) - Jacob Alheid
- add the scripts-to-rule-them-all harness and toxin drop-ins - (d98c278) - Jacob Alheid

- - -

Changelog generated by [cocogitto](https://github.com/cocogitto/cocogitto).
