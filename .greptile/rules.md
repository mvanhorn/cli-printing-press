# Review generator and runtime changes

- Follow a changed option through parsing, generation, emitted code and
  command output. Compare a generated client with and without the optional
  feature. Check the fallback template as well as the default one.
- Trace pagination through an empty intermediate page, a repeated cursor
  and a partial error. Verify that limits, filtering and output counts refer
  to the same records and the client can terminate.
- For an authenticated request that redirects, check the destination before
  forwarding headers or navigating a browser. Verify that diagnostics and
  generated examples redact sensitive values.
- Check offline and dry-run paths before network setup or writes. For a
  verifier change, give an example of an invalid artifact it would accept
  or a valid artifact it would reject.

Name the affected generated command or pipeline stage. Check the relevant
golden case's artifact list before requesting a fixture update.
