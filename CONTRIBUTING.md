# Contributing

Use Go 1.26.12 or newer, Git and Make. Clone the repository and run
`make verify` from its root. This checks module integrity, formatting, vet,
unit tests, builds and a dry run against the example registry. The summary
and individual logs are under `.verify/`.

Run `make verify-full` before submitting a pull request. It adds race tests
and needs a C compiler on a supported platform. Include the summary from
`.verify/summary.md`, explain the behavior you changed, and cover it with a
test. For user-visible changes, show the result using fictional data.

Use example domains and synthetic identifiers in fixtures. Keep private
registry data and provider responses out of commits. See [Security](SECURITY.md)
for vulnerability reports.
