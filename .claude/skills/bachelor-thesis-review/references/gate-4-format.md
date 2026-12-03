# Gate 4: Format

Question: does the document follow the format basis that was chosen?

## Basis first

Read `.thesis/profile.md`. If it does not exist, ask for the school, then:

- If `profiles/<school>.md` exists, use it after the student confirms it.
- If the student has a rule, template or defended thesis, build `.thesis/profile.md` from them, with a source for each value. Sort each value: `required` (written in a rule or official template; also put it in `.thesis/profile.json`), `inferred` (seen in a defended thesis, with no written rule) or `unspecified` (write "not specified" and do not guess).
- Otherwise use `profiles/generic.md`.

Open the report by naming the basis and its status. A profile is not an official rule unless the school says so. Without a written rule, do not present common practice as a requirement: report those items as `low`, labelled "common practice, not a rule of this school". Never state or confirm that the document complies; send the student to the advisor or faculty for that.

## Checks

| Item | How |
|---|---|
| Paper, margins, base font and size | Script for `.docx` and PDF; the PDF is the only source of these values for Typst and LaTeX. On a PDF it measures the left, right and top margins and the body size, not the bottom margin, where page numbers sit. It compares only the values the profile sets; otherwise it lists the actual values for you to report |
| Line and paragraph spacing, indents | Inspect the document; a `.docx` may override styles directly |
| Page numbers: position, style change between front matter and body | Inspect the PDF pages |
| Length | Script: the PDF's page count against `pages` in `.thesis/config.json`, which the school or advisor set. Say what the limit counts, if known, and ask when it is not |
| Cover and title page fields | Compare with the profile. Check that placeholders are gone |
| Order of front matter | Compare with the profile |
| Captions: tables above, figures below, numbering by chapter | Sample every chapter |
| Equations | Numbered and consistent |
| Reference style | One style throughout; every entry complete |
| Headings use real heading styles, so the table of contents can update | Script reports heading structure in `.docx` |
| Markdown symbols or draft marks left in the document | Script |

## Figures

The basis for figures is `docs/figures.md`, if the student has one. Without it, judge the figures against each other, and suggest that the student settle conventions there.

Look at each figure as it prints: open the PDF at 100% zoom, or render its pages. With no PDF, open the image files, and compare their width in pixels with the width the source inserts them at. The script reports images shrunk by very different amounts: when drawn with one text size, their text prints at sizes as different as the shrinking.

| Check | Finding |
|---|---|
| Each figure shows what the evidence holds: components, tables and calls that exist in the code and are enabled in the configuration, and chart values that match the data | `high`, reported under gate 1, even when only the figures were asked about |
| Text in each figure is readable on paper: not far below the body size, and not below the size the conventions set (about 8 pt is common practice) | `medium` when text cannot be read at print size; otherwise `low` |
| Figures of one kind have about the same text size | `medium` when one prints text twice the size of another. Name the cause when visible, usually a large drawing shrunk to fit |
| A color means the same in every figure, and a legend or the text says what it means | `medium` when one color carries a meaning in one figure and none, or another, in the next |
| Figures of one kind share one notation and one look: shapes, stereotype marks (« » or << >>), arrows, font | `low` for one figure; `medium` when styles are mixed throughout |
| Each drawn figure has a source the student can edit and rebuild | `low` for an image with no source in the project |
| Screenshots are cropped to what the text discusses, readable, and free of personal data, keys and internal addresses | `medium` for data that should not be shown |

Labels and the names of figure kinds in captions are terms: check them in gate 5. Credit for a borrowed figure belongs to gate 1.

## Limits

- Say what you checked and how. If you could only read the file structure, say the file should also be opened in its own editor, because display can differ.
- If there is no PDF, say that page-level checks were skipped.
- Inspect a page of each kind: cover, front matter, chapter opening, body with figure, references, appendix.
