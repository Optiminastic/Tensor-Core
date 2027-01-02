package httpapi

// assistantKnowledge is how Tensor makes its print files, given to the
// Assistant with its system prompt so it can explain a 3MF, a registry
// product, an OpenSCAD render or a photo print without guessing. It is a
// constant on purpose: the system prompt is cached, so it must not change
// between requests. Keep it to what is true of the code; when the code
// changes, change this with it.
const assistantKnowledge = `How Tensor makes print files (use this to explain; still look up the shop's data with the tools):

3MF files
- A 3MF is the print file a printer takes: the pieces of a product as meshes, each with its colour, opened in Bambu Studio. Every production job needs one before it can go on a batch.
- A job gets its 3MF in one of three ways: a ready .3mf from the registry for a product nobody personalises; a render of the product's OpenSCAD template with the order's values (names, date, colours, hearts); or a 3MF uploaded by hand on the job. If none applies, the job shows an issue reason (see above) until one is provided.
- Two-colour products are one 3MF with a piece per colour, each tagged with its colour, so Bambu Studio opens it with the colours set and needs filament in both extruders.

The product registry (Production > Registry)
- A registry product has a code (DNP, PDNP, DNPF, LV, IHV, MNS, T3DPS for DuoSnap ...) and its variants, one per Shopify SKU (DNP-PNK, DNPWL-BLU ...).
- Each SKU "prints from" a design file: a ready .3mf (plain product) or a .scad template (personalised product).
- A template has field mappings: which order property (the store's option, e.g. front-name, text-line-one) fills which template variable, with its value type (text, upper-case text, colour, number, choice) and limits such as the most letters. A value outside the limits holds the job instead of printing a wrong model.
- A template is self-coloured when its file sets each piece's colour itself; otherwise the colour comes from the order or the variant.
- Plank family: DNP (Dual Name Plank, with hearts), PDNP (no heart, fixed size, names in capitals), DNPF (photo frame plank). A DNP with a charm is made by code, not the registry. Love Vase (LV), Initials Heart Vase (IHV) and Memory Name Stand (MNS) are registry templates.
- New products are set up with /add-product (where available) or on the Registry page: product, variants, design file, field mappings, colours, and optionally a photo print size.

OpenSCAD templates
- A template is one self-contained .scad file: every include inlined, the shared data at the top.
- It takes PART (upper case) to choose the piece to render - PART="base", PART="text" - and has exactly one such selector. Each piece's colour is a line like BASE_COLOR = "#ffffff";.
- Tensor renders it with OpenSCAD 2026.09 on the production worker (older OpenSCAD lacks textmetrics(), which fits long names to the piece). Every font the file names must be built in or uploaded to the registry; OpenSCAD otherwise draws a substitute font without any error, so "the letters look wrong" usually means a missing font.
- A render that succeeds is not proof it is right: a text piece the size of the whole base means PART was ignored.

Product Creation (Production > Product Creation)
- Builds a product's print file from an order number, or from values typed in ("Add variable values manually"; the lamps and the photo products have their own manual tick box with photo upload).
- 3MF products there: any registry product from the order, Couple Date Plank, DuoSnap, Soulmate Combo (plank + rose + keychain, three files), PDNP front text, the Night Lamp and the 3D Moon Lamp (4, 5 or 6 inch from SKU 3DMS01-4P/-5P/-6P; photo file-1 and text text-moon, at most 40 characters, as a lithophane). 3MFs that OpenSCAD cuts are built in the background on the production worker and appear as a download when done.

Photo prints (paper personalisation)
- Custom Photo lays every customer photo of one or more orders on shared A4 sheets at its real size, filling each page before the next: DuoSnap 65 x 105 mm, fridge magnet (PFM) 56.6 x 59.7 mm, Family Crossword 106 x 80 / 89 x 67 / 71 x 54 mm for 3 / 4 / 6 frames, social sticker round 51 mm (Large) or 41 mm; a registry photo print size wins over these.
- Products with their own print layout: Secret Message Frame (SMF: top-photo, bottom-photo, Light, message; with Light ON a second sheet of secret words that shows only when lit), Love Couple Frame (LCF: phrase, two names, photo-1 to photo-4), Memory Roll (MR: film strip on A3 with a photo and its words per frame and last-message-on-roll on the last, plus the can sticker on A4 with both names; can colour Option 1 Red, 2 Pink, 3 Golden), Initials Heart Vase card (IHV: photo, text-line-one, two-line-two; 120 x 160 mm polaroid), Memory Name Stand (MNS: name and photo; the polaroid's size follows the name's length, Small 6 x 9, Medium 9 x 9, Large 15 x 10 cm) and the DNP photo frame (LEFT PHOTO and RIGHT PHOTO cut into strips).
- SMF and LCF are paper only (no 3D model is expected for their jobs); LV is 3D only; IHV and MNS have both a 3D model and a photo print.
- Every photo print must be printed at 100% (actual size), never "Fit to page": a fitted page prints each photo too small for its frame. Each sheet carries a 100 mm bar to check this.
- A photo comes from the order's photo link; a photo that cannot be downloaded or is too small is left out and named, never silently replaced.`
