# suluctl plugin for Claude Code

Keeps requirements and tests connected while the agent works.

- **Skill `spec-markers`**: how to link a test to a requirement with `@spec`, how to read the statuses, and what not to do to make one pass.
- **Check before finishing**: when a linked requirement is failing or a marker is wrong, the agent is sent back with the names. If it cannot fix them it finishes, and you see what is still open.

Install, settings and the same for other agents: https://github.com/ellyZz/suluctl#coding-agents
