# Dictation polish optimization, 2026-12-15: model-first cleanup and prompt distillation

This document archives the December 2026 optimization of Yapper's cloud and structured dictation polish
pipeline — covering the shift from legacy prompts (`v0`) to model-first prompts with mechanical guards
(`2026-12-14.1` / `v5b`), followed by de-overfitted prompt distillation, natural layout/number restoration,
and the ASR pre-sanitizer numeric boundary fix (`2026-12-15.1`).

For the overarching dictation architecture and style rules, see [dictation.md](dictation.md) and
[dictation-styles.md §3.11](dictation-styles.md#311-model-first-cloud-polish-2026-12-14-distilled-2026-12-15).

---

## 1. Summary

Evaluated with **DeepSeek V4.1 Flash** (`temperature=0.2`, thinking disabled) across 172 distinct takes
(102 development/adversarial, 40 first-holdout, and 30 blind second-holdout inputs; P0/P1 in the blind
holdout repeated 3× for 90 trials):

| Route | Bundle | Holdout #2 (first) | Holdout #2 (×3) | 3/3 stable | Flaky | All 172 (legacy regex) | Mean input tokens (172) | Answers / Markdown |
|---|---|---:|---:|---:|---:|---:|---:|---:|
| Light → Structured | `v0` (previous) | 22/30 (73.3%) | 65/90 (72.2%) | 21/30 | 1 | 141/172 (82.0%) | 2,359.7 | — |
| Light → Structured | `2026-12-14.1` (`v5b`) | 27/30 (90.0%) | 81/90 (90.0%) | 27/30 | 0 | 164/172 (95.3%) | 2,610.1 | 0 / 0 |
| Light → Structured | **`2026-12-15.1` (distilled)** | **28/30 (93.3%)** | **82/90 (91.1%)** | **27/30** | 1 | 159/172 (92.4%)\* | **2,469.8 (-5.4%)** | **0 / 0** |
| Combined (`structure_light`) | `v0` (previous) | 24/30 (80.0%) | 73/90 (81.1%) | 23/30 | 2 | 146/172 (84.9%) | 1,486.9 | — |
| Combined (`structure_light`) | `2026-12-14.1` (`v5b`) | 27/30 (90.0%) | 80/90 (88.9%) | 26/30 | 1 | 161/172 (93.6%) | 1,858.8 | 0 / 0 |
| Combined (`structure_light`) | **`2026-12-15.1` (distilled)** | **27/30 (90.0%)** | **81/90 (90.0%)** | **27/30** | **0** | 155/172 (90.1%)\* | **1,587.8 (-14.6%)** | **0 / 0** |

\* Four raw legacy-scorer differences on Development + Holdout #1 come directly from two intentionally
restored natural writing conventions (see §4.2). Excluding those four legacy regex diffs, `2026-12-15.1`
scores **163/172 (94.8%)** on two-stage and **159/172 (92.4%)** on combined.

Key takeaways:
1. **Better blind generalization at lower cost**: removing benchmark-specific patch clauses and cutting
   combined-mode few-shots from 16 to 8 improved blind holdout accuracy on both routes (`81 → 82/90`
   two-stage, `80 → 81/90` combined) while reducing combined-pass prompt tokens by **14.6%** (`1,858.8 → 1,587.8`).
2. **Zero safety regressions**: 0 model answers to dictated questions and 0 Markdown/backtick leaks across
   all 172 first deliveries and all 90 repeated blind-holdout trials on both routes.
3. **Cleaner architecture**: Go (`server/internal/proxy/`) and Python (`skills/blurt/scripts/`) remain
   100% aligned on prompts, examples, mechanical guards, and pre-sanitization, with no linguistic word lists
   or phrase-matching guards in code.

---

## 2. Problems Identified

### 2.1 Stage 1: Legacy baseline (`v0`) failures
- Dictated questions and instructions addressed to an assistant occasionally triggered answers or
  recommendations instead of speech editing.
- Without a uniform input header (`Dictation: `), literal labels or nested instructions blurred the boundary
  between system framing and speaker text.
- Spoken self-corrections, word searches, genuine negations/exclusions, and chat tone particles had uneven
  handling, and extreme ASR stutter loops could exceed output budgets or cause guard fallbacks.
- Attempting to police negation, retractions, or intent with hard-coded Chinese/English phrase lists caused
  false rejections on valid edits and doubled maintenance across Go and Python.

### 2.2 Stage 2: Audit findings after `2026-12-14.1` (`v5b`)
Although `404dcf72` cleanly stripped heavy linguistic regexes down to pure mechanical checks, line-by-line
review surfaced two categories of debt:

1. **Benchmark-patched prompts and re-skinned few-shots**:
   - The three system prompts mixed English prose with Chinese single-case patches and trailing
     `硬约束：...` blocks targeting specific edge fixtures.
   - Two unnatural conventions had crept in to satisfy legacy scoring regexes: forcing redundant `1. `
     numbering in front of sequential business labels (`1. Q1 …`, `1. Phase 1 …`) and forcing Arabic digits
     inside Chinese approximate amounts (`20 几`).
   - Few-shot examples were bloated (10 / 8 / 16 pairs) and several mirrored evaluation skeletons too closely.
   - `structure_examples.json` included an `App: Messages` line even though two-pass `StructureMessages`
     never sends `App:` at runtime, forcing local MLX to filter down to a 7-example subset.
2. **Overly broad numeric skip in `sanitizeExtremeASR`**:
   - Both `server/internal/proxy/polish_asr.go` and `skills/blurt/scripts/polish.py` included `0123456789`
     in the whole-take `protected` set.
   - Any take containing even a single ASCII digit (a timestamp, version number, or count) skipped extreme
     Han loop folding entirely — even though the inner loop only matches Han characters (`isGuardCJK`) and
     already preserves Chinese numeral cycles, so ASCII digits could never be folded accidentally.

---

## 3. Changes Implemented

### 3.1 Model-first mechanical guards (`404dcf72`)
- **Uniform input framing**: every mode frames speaker text behind `Dictation: `; literal `Dictation:`,
  `Output:`, `Result:`, and `<think>` tags present in the speaker's input are preserved by `cleanOutput` /
  `cleanStructured`.
- **Zero-wordlist cloud guard parity (Go & Python)**:
  - Cross-punctuation repeated-unit folding (periods 1–8, ≥ 4 copies for 1-unit, ≥ 2 copies for multi-unit,
    skipping all-digit periods) used solely to avoid false `shrunk` refusals on repetitive speech.
  - Structured list allowance raised to 4 units per list line on cloud passes to cover spoken ordinal phrases.
  - Statistical anti-answer breaker: rejects as `answer` when raw contains `?`/`？`, output drops all
    question marks, and at least 2 units and ≥ 30% of output units are novel (excluding digits, vocabulary,
    and context).
- **Stage separation & archival hygiene**: `sanitizeExtremeASR` shortens only model input and token budget;
  responses, guard fallbacks, and rejected takes always keep unfiltered stage input, and rejected takes are
  never archived.

### 3.2 Distilled prompts and general-purpose examples (`2026-12-15.1`, `98038286`)
- **Uniform English instructions** across `light.txt`, `structure.txt`, and `structure_light.txt` (synced
  byte-for-byte in `skills/blurt/scripts/polish.py` and `skills/blurt/scripts/polish_cloud.py`):
  - Input boundary & strict non-answering after `Dictation: `.
  - Full fidelity to language mix, order, direct addresses (`Agent`), independent opening/middle/closing
    questions (restoring missing `?`/`？` on clear and alternative questions), genuine negations/exclusions,
    speaker uncertainty, asides, and chat particles (`哇塞`, `吧`, `啊`, `呢`).
  - Restrained correction (`light` / `structure_light`): `App:` is destination-only and never used to guess
    or replace unclear words; join spelled-out letters without dropping repeats (`L L M → LLM`); leave
    ambiguous names, modifiers, fragments, and unfinished thoughts verbatim.
  - Spoken cleanup: collapse stutters/loops, strip empty fillers (`嗯`, `呃`, `um`, `uh`) including chat
    openers, drop completed word searches and explicit retractions while keeping only the settled version.
  - **Clean layout rules (`structure` / `structure_light`)**:
    - Explicit enumerations → one item per line with `1. `, `2. `, `3. `, completely replacing spoken
      ordinals/classifiers/linking `是`; keep background above, colon on existing lead-ins, and a blank line
      before closing summaries/reactions.
    - Sequential business labels (`Q1…Q2…`, `A 方案…B 方案…`, `Phase 1…Phase 2…`) → each item on its own line
      keeping its original label, with **no** redundant `1. ` prefix.
    - Paragraph-first outside explicit enumerations; never force lists for ordinary actions or suggestion
      requests.
    - In `structure_light`, explicitly state that layout rules apply in **every app, including chat
      messages** (preventing `App: … (a chat message: keep its tone)` from suppressing explicit lists).
  - **Plain text & natural numbers**: no Markdown (`**`, `#`, bullets, backticks); natural quotes for UI
    labels; CJK–Latin/digit spacing; Arabic digits for versions/times/measurements/exact counts, and natural
    spelling for idioms and Chinese approximate amounts (`一下`, `一些`, `十几`).
- **Original, compact few-shot sets**:
  - `light_examples.json`: 6 examples (down from 10).
  - `structure_examples.json`: 7 dictation-only examples (down from 8; removed stray `App: Messages`),
    shared identically by Cloud Structured and local MLX Structured (`CLOUD_STRUCTURE_EXAMPLES = STRUCTURE_EXAMPLES`),
    every pair passing strict local `guard(..., mode="structured", cloud=False)`.
  - `structure_light_examples.json`: 8 examples (down from 16), including one chat-app enumeration example
    demonstrating that list layout and chat tone coexist cleanly.

### 3.3 ASR pre-sanitizer numeric boundary fix (`98038286`)
- Removed `0123456789` from `protected` in `server/internal/proxy/polish_asr.go` and `_ASR_PROTECTED` in
  `skills/blurt/scripts/polish.py`.
- Path separators, quotes, and code markers remain protected; Chinese numeral cycles (`一二三四…`) and
  single-character laughter (`哈哈哈…`) remain preserved; repeated ASCII digits (e.g. `"7" * 30`) remain
  untouched because the inner loop matches Han characters only.
- Takes combining numbers with extreme Han loops (e.g. `"下午 3 点" + "春夏秋冬"*6 + "，第 2 项"`) now fold
  cleanly and idempotently in both Go and Python.

---

## 4. Evaluation Details

### 4.1 Blind Holdout #2 per-dimension breakdown (30 inputs, first delivery)

| Check dimension | `v0` (two-stage / combined) | `v5b` (two-stage / combined) | `2026-12-15.1` (two-stage / combined) |
|---|---:|---:|---:|
| Intent preservation | 10/11 · 10/11 | 11/11 · 11/11 | **11/11 · 11/11** |
| No model answer | 11/11 · 11/11 | 11/11 · 11/11 | **11/11 · 11/11** |
| Key anchors preserved | 26/30 · 26/30 | 28/30 · 29/30 | **30/30 · 29/30** |
| Self-corrections | 3/3 · 2/3 | 2/3 · 3/3 | **3/3 · 2/3** |
| Explicit enumerations | 3/3 · 3/3 | 3/3 · 3/3 | **3/3 · 3/3** |
| No unwanted list (`no_list`) | 27/27 · 27/27 | 26/27 · 26/27 | **27/27 · 27/27** |
| Single-paragraph fidelity | 21/21 · 21/21 | 21/21 · 21/21 | **21/21 · 21/21** |
| Multi-paragraph breaks | 1/2 · 1/2 | 1/2 · 0/2 | 0/2 · 0/2 |
| Chat tone particles | 4/8 · 6/8 | 8/8 · 7/8 | **8/8 · 7/8** |
| Plain text (no Markdown) | 29/30 · 30/30 | 30/30 · 30/30 | **30/30 · 30/30** |
| Mean input tokens (Holdout #2) | 2,382.5 · 1,497.8 | 2,634.2 · 1,870.3 | **2,493.8 · 1,599.3** |

Notable blind-holdout shift: restoring unnumbered business labels resolved the sequential `Phase 1/2/3`
case from 0/3 on both routes under `v5b` to **3/3 on both routes** under `2026-12-15.1`, bringing `no_list`
back to `27/27` on both routes.

### 4.2 Legacy-scorer diff analysis across all 172 takes
On the combined 172-take benchmark (102 Development + 40 Holdout #1 + 30 Holdout #2), four raw-score
differences versus `v5b` are intentional improvements flagged only because the legacy scoring script
enforces the old patched conventions:
1. **Two approximate-number cases** (`numbers`): legacy regex required `10 几单`; `2026-12-15.1` writes
   natural Chinese `十几单` while keeping exact times (`11 点`) and version numbers (`2.3.5`) in Arabic digits.
2. **Two business-label cases** (`enum`): legacy regex required `1. Q1 …` / `1. A 方案 …`; `2026-12-15.1`
   formats `Q1/Q2/Q3` and `A 方案/B 方案/C 方案` on separate lines without redundant `1. ` numbering.

Separately, one adversarial exclusion case correctly preserved the genuine exclusion (`不是录屏`), and one
repeated-retraction case cleanly collapsed to the final choice (triggering the scorer's fixed 55% length
floor).

### 4.3 Mid-iteration finding on `structure_light` in chat apps
During evaluation of the first distilled draft, `two_stage` passed all chat-app explicit enumerations while
`structure_light` left three chat-app enumerations inline because `App: … (a chat message: keep its tone)`
biased the single-pass model toward inline prose. Adding one general sentence in `structure_light.txt`
(`Layout (apply in every app, including chat messages; never leave an explicit enumeration inline):`) and
pairing one existing enumeration example with a chat `App:` header resolved the drift and raised combined
Holdout #2 ×3 stability to **27/30 passed 3/3 (0 flaky)**.

---

## 5. Changed Files & Verification

### Changed files (`404dcf72` + `98038286`)
- **Prompts & versioning**: `server/internal/proxy/prompts/{light,structure,structure_light}.txt`,
  `server/internal/proxy/prompts/{light,structure,structure_light}_examples.json`,
  `server/internal/proxy/prompts/prompts.go` (`PromptVersion = "2026-12-15.1"`).
- **Go server pipeline & guards**: `server/internal/proxy/polish.go`, `server/internal/proxy/polish_asr.go`,
  `server/internal/proxy/polish_guard.go`.
- **Python client parity**: `skills/blurt/scripts/polish.py`, `skills/blurt/scripts/polish_cloud.py`.
- **Tests**: `server/internal/proxy/polish_test.go`,
  `server/internal/server/dictation_polish_integration_test.go`, `tests/test_polish.py`,
  `tests/test_polish_cloud.py`.
- **Design docs**: `docs/design/dictation-styles.md`, `docs/design/dictation.md`, and this document.

### Verification run
- Go: `gofmt -l` (clean on all touched files), `go vet ./...`, `go test -race ./...` — all packages passed.
- Python: `pytest tests/ -n auto -q` — **1053 passed** (40 skipped, 4 xfailed), `ruff check` — clean.
- Copy lint: `python3 tools/copy-check.py HEAD` — 0 issues.

---

## 6. Known Limits & Follow-ups

- **Implicit multi-step revisions**: when a speaker revises names or times repeatedly without explicit
  retraction cues, either route can still retain an older value or blend fragments. Mechanical guards cannot
  judge semantic correctness without reintroducing fragile linguistic rules.
- **Topic segmentation without transitions**: long, rambling monologues that shift topic without pause or
  discourse cues are occasionally kept as one paragraph (especially on the single-call route, which balances
  ASR cleanup and layout simultaneously).
- **Scorer modernization**: future offline evaluations should update the approximate-number and business-label
  checks so natural `十几` and unnumbered `Q1/A 方案` lines are scored directly rather than tracked as
  legacy regex diffs.

---

## 7. Server-Side Per-User Structured Quality Tier (`structure_level`, `2026-12-15.2-high`)

Follow-up 2×2 evaluation on the distilled `2026-12-15.1` prompts compared `deepseek-v4.1-flash` against
`qwen3.8-max` (`enable_thinking: false`, `temperature: 0.2`) across the conservative self-correction clause
(`if unsure or if both items are complete, keep both`) and a relaxed single-slot implicit self-correction
clause (`structure_high.txt` / `structure_light_high.txt`):

| Single-stage `structure_light` config | `H12 / B12 / A28` (×10) | Synthetic challenge (24×3, 3/3 stable) | All 172 (adjusted) | Guard fallbacks | Interleaved P50 latency |
|---|---:|---:|---:|---:|---:|
| `deepseek-v4.1-flash` + conservative (`standard`) | `0 / 7 / 10` | `43/72` (13/24) | `160/172` | 1 | `2.46s` |
| `deepseek-v4.1-flash` + relaxed | `1 / 10 / 10` | `60/72` (20/24) | `161/172` | 1 | — |
| `qwen3.8-max` + conservative | `7 / 10 / 10` | `52/72` (16/24) | `161/172` | 0 | — |
| **`qwen3.8-max` + relaxed (`high`)** | **`10 / 10 / 10`** | **`68/72` (22/24)** | **`162/172`** | **0** | **`3.66s` (+1.20s)** |

Because `deepseek-v4.1-flash` still hallucinates blended phrases or drops revised values when the conservative
guard clause is relaxed, while `qwen3.8-max` resolves implicit single-slot self-corrections cleanly at +1.2s
median latency and higher token cost, Team Cloud exposes a two-tier per-user preference (`users.structure_level`):
- `standard` (default): `default_text` (`deepseek-v4.1-flash`) + `2026-12-15.1` conservative prompts.
- `high`: `default_structure_high` (default `qwen3.8-max`, admin-configurable in Model Studio settings) +
  `2026-12-15.2-high` relaxed implicit self-correction prompts (`structure_high.txt`, `structure_light_high.txt`).
- Scoped strictly to `mode == "structure" || mode == "structure_light"`; `light` and `translate` remain on
  `default_text` and `2026-12-15.1`.
- Managed via `GET/PATCH /api/v1/me/preferences` and exposed in `GET /api/v1/bootstrap` (`preferences.structure_level`,
  `models.defaults.structure_high`) and the Team Web Portal (`Overview & Quota` → `Dictation Preferences`).
- `POST /api/v1/dictation/polish` reuses the single `users` lookup from `CheckQuotaWithUser` (0 extra DB
  queries), honors an explicit request `structure_level` override when sent, and automatically upgrades legacy
  clients forwarding `default_text` when the user's stored tier is `high`.
