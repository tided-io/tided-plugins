# `tided-reader-pdf`

Zero-dependency, `CGO_ENABLED=0` isolated external PDF reader for [TIDED](https://github.com/tided-io/tided) speaking the `tided.reader/v1` JSON stdin/stdout contract ([`tided-spec`](https://github.com/tided-io/tided-spec)).

## Build

```sh
CGO_ENABLED=0 go build -o tided-reader-pdf .
```

Place `tided-reader-pdf` on your `PATH` or point `TIDED_READER_PDF=/path/to/tided-reader-pdf` and set `reader = "pdf"` on a module in `tided.toml`.

## Behavior

- Clean-room Go stdlib parser supporting uncompressed and `FlateDecode` PDF 1.x text streams with bounded per-stream decompression (`8 MiB` cap against zip bombs).
- Extracts `/Info` `/ModDate` (falling back to `/CreationDate`) into RFC3339 UTC `source_as_of` (`source_as_of_basis = "reader-meta"`), rejecting malformed or future dates as `basis = "none"`.
- Emits per-page byte-span `sections[]` and enforces `max_pages` and `max_bytes` caps honestly (`truncated = true`, `coverage.text = "partial"`).
- Fails closed on encrypted (`/Encrypt`) or malformed PDFs.
