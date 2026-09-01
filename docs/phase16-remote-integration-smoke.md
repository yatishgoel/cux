# Phase 16 remote-integration smoke record

This file exists to be pushed, proposed and merged by cux itself, as the
acceptance test for Phase 16's remote integration.

It changes no runtime behaviour. It is documentation, and its only purpose is to be
a harmless thing to move through:

```
candidate → branch → pull request → CI → merge → post-merge verification
```

Each of those is a separate approval. What the exercise proves is that the commit
reviewed is the commit pushed, is the pull request's head, is the commit whose CI
passed, and is the commit approved for merge — and that cux refuses to proceed when
any of them differs.

If you are reading this in the repository, that sequence completed. The details are
in `docs/cux-remote-integration.md` and the Phase 16 report.
