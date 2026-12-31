---
title: "Measure FTS5 writes on a repeated full sync"
date: 2026-12-31
category: performance-issues
module: internal/generator/templates
problem_type: performance_issue
component: store
symptoms:
  - "Repeated full syncs grow the trigram index while the row count and search results stay the same"
root_cause: code_generation_bug
resolution_type: code_fix
severity: medium
tags: [sqlite, fts5, store, sync, trigram]
---

# Measure FTS5 writes on a repeated full sync

## Why size can hide the problem

In [#5637](https://github.com/mvanhorn/cli-printing-press/issues/5637), every upsert deleted and reinserted a generic search entry. FTS5 accumulated segments even when every searchable string stayed the same. A segment merge could make the index smaller on a run that still rewrote every entry.

For example, replaying 80 rows of 520 eight-digit hex strings in a generated store took the index from 3.1 MB to 6.0 MB to 8.9 MB. On the fourth pass it fell to 5.6 MB, even though SQLite reported 16,057 row changes on that connection.

## What to compare

In [the store template](../../../internal/generator/templates/store.go.tmpl), refresh the resource first. Derive search text from the merged data, visiting object keys in sorted order and arrays in their original order. Compare the actual FTS row at the derived rowid with the expected ID, resource type and text. Comparing only the incoming payload to the cached JSON misses a deleted or stale index entry and treats metadata edits as search changes.

## Regression test

Use a resource without a typed projection. Pin the test database to one connection with `SetMaxOpenConns(1)` and read `SELECT total_changes()` before and after each committed batch. The counter includes FTS5 shadow table writes. For an unchanged batch of 80 records, the expected difference is 80. Each resource still gets its sync timestamps refreshed.

[The generated-store test](../../../internal/generator/testdata/store_fts_replay_test.go) also checks the index directly after reconciliation. A search alone can hide an orphaned entry because it joins against the deleted resource.
