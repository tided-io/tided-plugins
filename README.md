<!-- markframe:start -->
<p align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/hero.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/hero-light.svg"/><img src="./brand/readme/hero.svg" width="100%" alt="TIDED Plugins — Isolated subprocess readers, drivers, and search adapters for TIDED."/></picture>
</p>

<p align="center">
  <a href="#architecture"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/nav-architecture.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/nav-architecture-light.svg"/><img src="./brand/readme/nav-architecture.svg" alt="Architecture"/></picture></a>&nbsp;
  <a href="./readers/pdf/README.md"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/nav-pdf-reader.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/nav-pdf-reader-light.svg"/><img src="./brand/readme/nav-pdf-reader.svg" alt="PDF Reader"/></picture></a>&nbsp;
  <a href="./drivers/cdp/README.md"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/nav-drivers.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/nav-drivers-light.svg"/><img src="./brand/readme/nav-drivers.svg" alt="Drivers"/></picture></a>&nbsp;
  <a href="#quick-start"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/nav-quick-start.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/nav-quick-start-light.svg"/><img src="./brand/readme/nav-quick-start.svg" alt="Quick Start"/></picture></a>&nbsp;
  <a href="https://github.com/tided-io/tided"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/nav-tided-io-tided.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/nav-tided-io-tided-light.svg"/><img src="./brand/readme/nav-tided-io-tided.svg" alt="tided-io/tided"/></picture></a>&nbsp;
  <a href="https://github.com/tided-io/tided-spec"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/nav-tided-spec.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/nav-tided-spec-light.svg"/><img src="./brand/readme/nav-tided-spec.svg" alt="tided-spec"/></picture></a>
</p>

<p align="center">
  <a href="./docs/DESIGN.md">
    <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/feature.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/feature-light.svg"/><img src="./brand/readme/feature.svg" width="100%" alt="Format-specific readers and drivers — zero core bloat."/></picture>
  </a>
</p>

<p align="center">
  <a href="./readers/pdf/README.md"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/card-pdf.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/card-pdf-light.svg"/><img src="./brand/readme/card-pdf.svg" width="48.8%" alt="readers/pdf (tided-reader-pdf)"/></picture></a>&nbsp;
  <a href="./drivers/cdp/README.md"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/card-drivers.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/card-drivers-light.svg"/><img src="./brand/readme/card-drivers.svg" width="48.8%" alt="drivers/cdp &amp; drivers/playwright"/></picture></a>
  <br/>
  <a href="./docs/DESIGN.md"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/card-search.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/card-search-light.svg"/><img src="./brand/readme/card-search.svg" width="48.8%" alt="tided-search-&lt;slug&gt;"/></picture></a>&nbsp;
  <a href="https://github.com/tided-io/tided-spec"><picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/card-spec.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/card-spec-light.svg"/><img src="./brand/readme/card-spec.svg" width="48.8%" alt="tided-io/tided-spec"/></picture></a>
</p>
<!-- markframe:end -->

<!-- markframe:block:sec-arch:start -->
<a id="architecture"></a>
<p align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/section-sec-arch.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/section-sec-arch-light.svg"/><img src="./brand/readme/section-sec-arch.svg" width="100%" alt="01 -- Core + Plugins Architecture"/></picture>
</p>
<!-- markframe:block:sec-arch:end -->

<!-- markframe:block:arch-layers:start -->
<p align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/diagram-arch-layers.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/diagram-arch-layers-light.svg"/><img src="./brand/readme/diagram-arch-layers.svg" width="100%" alt="TIDED OPEN-SOURCE PLUGIN BOUNDARY -- CONTRACTS / CORE DISPATCH / ISOLATED PLUGINS"/></picture>
</p>
<!-- markframe:block:arch-layers:end -->

<!-- markframe:block:pdf-flow:start -->
<p align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/diagram-pdf-flow.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/diagram-pdf-flow-light.svg"/><img src="./brand/readme/diagram-pdf-flow.svg" width="100%" alt="TIDED-READER-PDF PIPELINE -- RAW PDF → /FILTER → TOUNICODE → INDEX"/></picture>
</p>
<!-- markframe:block:pdf-flow:end -->

<!-- markframe:block:sec-contracts:start -->
<a id="contracts"></a>
<p align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/section-sec-contracts.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/section-sec-contracts-light.svg"/><img src="./brand/readme/section-sec-contracts.svg" width="100%" alt="02 -- Contracts &amp; Reference Plugins"/></picture>
</p>
<!-- markframe:block:sec-contracts:end -->

<!-- markframe:block:plugins-table:start -->
<p align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/table-plugins-table.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/table-plugins-table-light.svg"/><img src="./brand/readme/table-plugins-table.svg" width="100%" alt="TABLE 1 — PLUGIN DIRECTORIES AND WIRE CONTRACTS"/></picture>
</p>

<details>
<summary>Copy as Markdown</summary>

| Directory | Contract | Role | Status |
| :--- | :--- | :--- | ---: |
| `readers/pdf/` | `tided.reader/v1` | Pure-Go PDF text & /ModDate extractor | active |
| `drivers/cdp/` | `fetch-worker JSON` | Pure-Go CDP browser, timers & PNG snapshots | active |
| `drivers/playwright/` | `fetch-worker JSON` | Isolated Playwright driver & PNG snapshots | active |
| `search/` | `tided.search/v1` | Community BYOK seed-URL search adapters | seam ready |

<sub>TABLE 1 — PLUGIN DIRECTORIES AND WIRE CONTRACTS</sub>

</details>
<!-- markframe:block:plugins-table:end -->

<!-- markframe:block:sec-start:start -->
<a id="quick-start"></a>
<p align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/section-sec-start.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/section-sec-start-light.svg"/><img src="./brand/readme/section-sec-start.svg" width="100%" alt="03 -- Build &amp; Verify"/></picture>
</p>
<!-- markframe:block:sec-start:end -->

<!-- markframe:block:quickstart-term:start -->
<p align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/code-quickstart-term.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/code-quickstart-term-light.svg"/><img src="./brand/readme/code-quickstart-term.svg" width="100%" alt="SESSION 1 — ZERO-DEP BUILD, PNG SNAPSHOT &amp; GATE · EXPAND BELOW TO COPY"/></picture>
</p>

<details>
<summary>Copy runnable commands</summary>

```bash
git clone https://github.com/tided-io/tided-plugins.git && cd tided-plugins
sh hack/ci.sh
(cd readers/pdf && CGO_ENABLED=0 go build -o ../../tided-reader-pdf .)
(cd drivers/cdp && CGO_ENABLED=0 go build -o ../../tided-driver-cdp .)
TIDED_DRIVER_CDP="$PWD/tided-driver-cdp" tided fetch https://example.com \
  -driver cdp -render-wait 2500ms -full-page -screenshot-out page.png
```

</details>
<!-- markframe:block:quickstart-term:end -->

<!-- markframe:block:contract-note:start -->
<p align="center">
  <a href="./CONTRIBUTING.md">
    <picture><source media="(prefers-color-scheme: dark)" srcset="./brand/readme/callout-contract-note.svg"/><source media="(prefers-color-scheme: light)" srcset="./brand/readme/callout-contract-note-light.svg"/><img src="./brand/readme/callout-contract-note.svg" width="100%" alt="NOTE: Apache-2.0 with DCO sign-off — build new readers in any language"/></picture>
  </a>
</p>
<!-- markframe:block:contract-note:end -->

<!-- markframe:footer:start -->
---

<div align="center">

<sub>Built with [markframe](https://github.com/grassclaw/markframe)</sub>

</div>
<!-- markframe:footer:end -->
