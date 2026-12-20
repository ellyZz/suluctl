---
name: spec-markers
description: Link tests to requirements with @spec markers and read which requirements are proven. Use when writing or changing tests in a repository that has openspec/specs, when implementing a requirement from a spec, or when `suluctl verify` reports something failing, unverified or a marker error.
---

# Link tests to requirements

`suluctl verify` answers which requirements are proven by passing tests. It reads three things from the repository: specs, test reports, and markers in test files. Your part is the markers and honest tests.

## Add a marker

When you write a test for a requirement, put a comment in the test file:

```
@spec user-auth#Password reset
```

- `user-auth` is the directory of the spec under `openspec/specs` (`openspec/specs/user-auth/spec.md`).
- `Password reset` is the text after `### Requirement:` in that file. Copy it; only case and extra spaces may differ.
- Use the comment syntax of the language. Put each marker on its own line, with nothing after the requirement name.
- A marker covers **every test in the file**. If a file tests several requirements, every marked requirement depends on all of its tests. So put the tests for another requirement in their own file.
- `@spec user-auth` without a requirement gives a status to the spec as a whole and to none of its requirements. Prefer naming the requirement.

Mark only what the tests really check. Read the scenarios of the requirement first: a test that does not exercise them is not evidence.

## Check the result

1. Run the tests so that they write a report. `verify` reads reports, it does not run tests, so an old report gives an old answer. It understands JUnit XML and allure-results in the usual places (`junit.xml`, `test-results`, `build/test-results`, `target/surefire-reports`, `allure-results`); pass another place with `--results`.
2. Run `suluctl verify`, or `suluctl verify --json` to parse it.

| Result | Meaning | What to do |
|---|---|---|
| passing | every linked test passed, and every marked file was in the reports | nothing |
| failing | a linked test failed | fix the cause, run the tests, check again |
| unverified | no linked test ran, one was skipped, or a marked file was not run | write or run the test if it belongs to your task; otherwise say it is unverified |
| marker error | the marker names a spec or requirement that does not exist | correct the name; if the requirement was renamed, use the new name |
| marked but not in any report | the tests did not run, or the report does not say where they live | run them; check that they write a report |

## Do not make a status pass

A status is only worth something if it is earned. Never, in order to change one:

- remove or rename a marker, or point it at an easier requirement
- skip, delete or weaken a test, or loosen its assertions
- edit a test report, or the requirement itself

If the test is wrong, fix it and say so. If the requirement is wrong, ask the user. If you cannot fix a failure, leave it failing and report it by name.

When you report to the user, "passing" means that the linked tests pass. It does not mean that the tests are sufficient.
