package personalise

// One closed solid per colour, for a file that colours pieces INSIDE a module.
//
// The Premium Christmas Decoration ornaments draw themselves as
//
//	module ornament() { color("white") body(); color("#E8B04A") name(); }
//
// and `--enable lazy-union` only keeps TOP-LEVEL objects apart, so OpenSCAD
// writes the whole ornament as one mesh with the colour on each triangle. A
// slicer can paint a mesh like that, but Tensor prints a part per filament,
// and cutting the mesh's surface apart by colour gives two open shells: a
// white body with holes where the letters are and a gold "name" that is only
// a floor and walls. Bambu Studio cannot fill an open shell, so the name
// sliced at 0.00 g and the ornament printed without it (JOB-117622-4).
//
// So each colour is rendered ON ITS OWN, as a solid, by the file itself. A
// few lines appended to the source shadow the built-in color() module:
//
//   - one pass echoes every colour the file asks for;
//   - then one pass per colour renders only the geometry under that colour,
//     which OpenSCAD unions into a closed solid - the body with its pocket,
//     the name filling it.
//
// Nothing in the designer's file changes, and nothing has to be configured:
// the colours and the shapes are the file's own.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"golang.org/x/image/colornames"
)

// ColourSolid is the geometry a file draws in one colour, as an STL.
type ColourSolid struct {
	// Hex is "#RRGGBB".
	Hex string
	// Written is the colour as the file wrote it - "white", "#E8B04A" - for
	// error messages.
	Written string
	STL     []byte
}

const (
	colourEchoMarker = "TENSOR_COLOUR|"
	colourOnlyVar    = "__tensor_only_colour"
)

// The overrides. A user module named like a built-in shadows it for the whole
// file, wherever it is defined, so appending is enough.
const (
	colourEchoOverride = "\n// Tensor: list the colours this file uses.\n" +
		"module color(c = undef, alpha = 1.0) { echo(str(\"" + colourEchoMarker + "\", c)); children(); }\n"
	colourOnlyOverride = "\n// Tensor: draw only the geometry in one colour.\n" +
		"module color(c = undef, alpha = 1.0) if (str(c) == " + colourOnlyVar + ") children();\n"
)

// RenderColourSolids renders template once per colour it uses, each pass
// keeping only that colour's geometry.
func (r *Renderer) RenderColourSolids(
	ctx context.Context, template string, params map[string]string,
) ([]ColourSolid, error) {
	source, err := r.templateSource(ctx, template)
	if err != nil {
		return nil, err
	}

	echo, err := r.renderSource(ctx, template, appendSource(source, colourEchoOverride), params, "echo", nil)
	if err != nil {
		return nil, fmt.Errorf("list %s's colours: %w", template, err)
	}
	written := colourValuesFromEcho(echo)
	if len(written) == 0 {
		return nil, fmt.Errorf("%s draws nothing in a colour", template)
	}

	only := appendSource(source, colourOnlyOverride)
	out := make([]ColourSolid, 0, len(written))
	for _, w := range written {
		hex, ok := ColourHex(w)
		if !ok {
			return nil, fmt.Errorf("%s uses a colour Tensor cannot read: %s", template, w)
		}
		pass := make(map[string]string, len(params)+1)
		for k, v := range params {
			pass[k] = v
		}
		pass[colourOnlyVar] = Quote(w)
		stl, err := r.renderSource(ctx, template, only, pass, "stl", nil)
		if err != nil {
			if errors.Is(err, ErrEmptyModel) {
				// A colour the file names but draws nothing in, from where it
				// is called - an empty name, say. Nothing to print.
				continue
			}
			return nil, fmt.Errorf("render %s's %s pieces: %w", template, w, err)
		}
		// Two spellings of one colour ("white" and "#FFFFFF") come back as
		// two solids with one Hex; the caller prints them as one part.
		out = append(out, ColourSolid{Hex: hex, Written: w, STL: stl})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s drew nothing in any colour", template)
	}
	return out, nil
}

func appendSource(source []byte, extra string) []byte {
	out := make([]byte, 0, len(source)+len(extra)+1)
	out = append(out, source...)
	out = append(out, '\n')
	return append(out, extra...)
}

// colourValuesFromEcho reads the colours the echo pass printed, in order of
// first appearance, each once.
//
// OpenSCAD writes `ECHO: "TENSOR_COLOUR|#E8B04A"`.
func colourValuesFromEcho(echo []byte) []string {
	var out []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(echo))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		i := strings.Index(line, colourEchoMarker)
		if i < 0 {
			continue
		}
		v := strings.TrimSuffix(strings.TrimSpace(line[i+len(colourEchoMarker):]), `"`)
		// echo() escapes quotes and backslashes inside the string.
		v = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// ColourHex turns a colour as OpenSCAD's str() writes it into "#RRGGBB":
// "#RRGGBB", "#RRGGBBAA", "#RGB", "#RGBA", a CSS/SVG name, or a vector
// "[r, g, b]" / "[r, g, b, a]" of 0-1 floats.
func ColourHex(written string) (string, bool) {
	v := strings.TrimSpace(written)
	switch {
	case v == "" || v == "undef":
		return "", false
	case strings.HasPrefix(v, "#"):
		h := v[1:]
		switch len(h) {
		case 3, 4:
			h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
		case 6, 8:
			h = h[:6]
		default:
			return "", false
		}
		if _, err := strconv.ParseUint(h, 16, 32); err != nil {
			return "", false
		}
		return "#" + strings.ToUpper(h), true
	case strings.HasPrefix(v, "["):
		fields := strings.Split(strings.Trim(v, "[]"), ",")
		if len(fields) < 3 || len(fields) > 4 {
			return "", false
		}
		var rgb [3]uint8
		for i := 0; i < 3; i++ {
			f, err := strconv.ParseFloat(strings.TrimSpace(fields[i]), 64)
			if err != nil || f < 0 || f > 1 {
				return "", false
			}
			rgb[i] = uint8(math.Round(f * 255))
		}
		return fmt.Sprintf("#%02X%02X%02X", rgb[0], rgb[1], rgb[2]), true
	default:
		c, ok := colornames.Map[strings.ToLower(v)]
		if !ok {
			return "", false
		}
		return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B), true
	}
}
