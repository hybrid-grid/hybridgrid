# Figures

Readers see the figures of a thesis side by side. When each figure is drawn on its own, each gets its own size, colors and notation, and the group ends up redrawing them all near the deadline. Settle the conventions once, before the first figure, and draw every figure by them.

## The conventions file

`docs/figures.md`, from `assets/figures.md`, holds one decision per line for the whole thesis:

| Decision | Example |
|---|---|
| One tool for each kind of figure, and one shared style file | PlantUML for UML diagrams, each file including `figures/style.puml`; matplotlib with `figures/thesis.mplstyle` for charts |
| Font, and text size as printed | One sans-serif font, 10 pt in every diagram, never below 8 pt |
| Printed widths | The full text width or half of it |
| Each color and its meaning | Orange: built by the group; grey: inherited. Or one neutral fill when color means nothing |
| Notation | UML 2.5 shapes; stereotypes in « »; one arrow style per relation |
| The name of each figure kind in captions | "Biểu đồ tuần tự", "Biểu đồ lớp", "Sơ đồ thực thể liên kết": one name per kind |
| Where sources live, and the command that rebuilds them | `thesis/figures/src/`, `make figures` |

You propose; the student decides. If the thesis already has figures, propose the conventions most of them follow, list the figures that depart from them, and let the student choose. Write the proposal into `docs/figures.md`, marked as a proposal, and still draw the figure you were asked for by it, so the student has something to judge; say which choices are open, and redraw if the student decides otherwise. Redraw only the figures the student asks for. A group keeps one file, as with `docs/terms.md`.

The 8 pt floor and the text sizes above are common practice. A rule from the school or advisor overrides them.

## Drawing a figure

1. **Read `docs/figures.md` and `docs/terms.md`.** If the conventions are not settled, propose them first, as above.
2. **Take the content from the evidence.** Draw only the components, tables, classes and calls that exist in the version described and that the deployed configuration enables. Another figure or the thesis text is not evidence: when one shows a component the code lacks, draw from the code and report the mismatch. Labels use the names in `docs/terms.md`.
3. **Use the tool and style file set for that kind.** Prefer a tool that lays out a text source, such as PlantUML, Mermaid, Graphviz, TikZ or a plotting library, over placing shapes at coordinates by hand: a hand layout must be redone at every change, and its styling drifts from figure to figure. Prefer vector output (SVG, PDF). For raster output, use at least 300 pixels per inch at printed size.
4. **Draw at printed size.** Set the canvas, or the plot's figure size, to the width the figure takes on the page, and insert it at that width. Then a size in the source is the size on paper. A large drawing shrunk to fit prints with tiny text, and two figures shrunk by different amounts print with different text.
5. **Keep the source** next to the output, with the command that rebuilds it. Change the source, never the image.
6. **Check it as printed.** Build the document and look at the page at 100% zoom: text no smaller than the conventions allow and about the size of the other figures, no label overlapping another, every color explained by a legend or the text, and still readable in grayscale. If the tool that renders the figure or the document is not installed, do not download or install it: give the student the command, say that the figure is not yet checked, and mark its width as provisional.
7. **Caption it** with the kind's name from `docs/figures.md`. Introduce the figure in the text before it, and interpret it after.
8. **Log it** in `docs/ai-log.md`, like text you drafted.

## Charts of results

- Generate charts from the raw data with a script kept in the project. Every number the text quotes from a chart has a `claims.csv` row.
- Label each axis with the quantity and its unit. Bar charts start at zero. A series keeps its color in every chart. No 3D and no decoration.

## Screenshots

- Crop to what the text discusses. Shrinking a full screen to the text width makes its text unreadable; crop, or zoom the application before capturing.
- Use one width for screenshots of one kind.
- Remove personal data, keys and internal addresses.
- Give the date and version when the text depends on them.

## Figures from other sources

A figure reproduced or redrawn from a source cites it in the caption, for example "Nguồn: [3]" or "Phỏng theo [3]".
