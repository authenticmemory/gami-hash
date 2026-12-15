# GAMI Hash handover CSV

GAMI Hash writes two different CSVs beside the chosen output path. The chosen
`<name>.csv` remains the local working manifest, with the unchanged header
`relative_path,size_bytes,file_hash,mtime_utc,source_record_id`. Its path-based
`source_record_id` is a resume key, **not** an institution catalogue ID. Keep
this file and its `.part.json` checkpoint and `_errors.log` locally.

After a run completes without file errors, `<name>_handover.csv` is published
for submission to GAMI App or import into GAMI Local. Its default header is:

```csv
file_hash,filename,source_record_id
```

`file_hash` is `sha256:` plus 64 lowercase hexadecimal digits. `filename` is
the encoded base filename only, without a directory. `source_record_id` is
blank because GAMI Hash cannot invent a durable institution-owned identifier.
An institution may fill that column with its own free-text catalogue ID and add
optional `metadata.<key>` columns before submission. Do not copy the working
manifest's path-derived ID into it. No path, byte size, or modification time is
included by default.

The handover uses RFC 4180 quoting, UTF-8 BOM, CRLF line endings, and the same
deterministic row order as the working manifest. It is written to a temporary
file and published without replacing an existing handover, protecting any
institution edits. If a run is interrupted, its checkpoint and working
manifest remain, but there is no finalized handover. If any eligible file
cannot be read, GAMI Hash keeps the working manifest and error log and does
not publish a submission-ready handover. Review the error log and rerun with a
new output name after fixing the source problem.

The CSV header is aligned with GAMI App's downloadable CSV and Excel samples
and GAMI Local's example. The three-column handover is the default for new
submissions. GAMI Local rejects the working manifest's `relative_path`,
`size_bytes`, and `mtime_utc` columns; do not import the five-column working
manifest there. GAMI App's bulk importer may accept other `file_hash`-based
layouts, but that does not change the default handover format.
