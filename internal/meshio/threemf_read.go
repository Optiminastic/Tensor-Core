package meshio

// Reading a 3MF back into coloured parts.
//
// The inverse of Write3MF, and deliberately its neighbour: one file writes the
// format and one reads it, so a change to how colour is carried cannot be made
// in one direction and forgotten in the other.
//
// This exists because a bed is merged from files that were themselves written
// here. orientation.LoadModel can already read a 3MF, but it flattens the whole
// package into one triangle soup - which is exactly the information that has to
// survive, since a plank's white base and coloured lettering are two objects and
// merging four planks means keeping them apart.

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"

	"github.com/Optiminastic/tensor-core/internal/orientation"
)

// modelPath is where the core spec puts the model, and where Write3MF puts it.
// The relationship in _rels/.rels is the general way to find it; every file this
// reads is one this package wrote, so the fixed path is checked first and the
// relationship is not parsed.
const modelPath = "3D/3dmodel.model"

// Read3MF returns each object in the package as a Part.
//
// A part whose object carries no material reference comes back with an empty
// Colour rather than an invented one. That is not a failure: an operator can
// upload a 3MF from anywhere for a non-generated job, and such a file has no
// opinion about colour. The caller decides what an uncoloured mesh should be
// printed as - guessing here would put a colour into a file that never said one.
func Read3MF(data []byte) ([]Part, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("not a 3mf package: %w", err)
	}

	var raw []byte
	for _, f := range zr.File {
		// Case-insensitive and separator-tolerant: the spec allows either
		// slash, and writers differ on capitalisation.
		if !strings.EqualFold(strings.ReplaceAll(f.Name, `\`, "/"), modelPath) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", modelPath, err)
		}
		raw, err = io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", modelPath, err)
		}
		break
	}
	if raw == nil {
		return nil, fmt.Errorf("3mf package has no %s", modelPath)
	}

	var m xmlModel
	if err := xml.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", modelPath, err)
	}

	// Materials are addressed by (pid, pindex): pid names a <basematerials>
	// group, pindex a <base> within it. Indexed by group id so an object
	// pointing at a group this file does not define resolves to nothing rather
	// than to whichever group happened to be first.
	groups := make(map[string][]string, len(m.Resources.BaseMaterials)+len(m.Resources.ColourGroups))
	for _, g := range m.Resources.BaseMaterials {
		colours := make([]string, 0, len(g.Base))
		for _, b := range g.Base {
			colours = append(colours, trimDisplayColour(b.DisplayColour))
		}
		groups[g.ID] = colours
	}
	// A colour group is addressed the same way, (pid, index). Tensor writes
	// its own files this way since 2026-12 (see plateXML), and OpenSCAD does
	// with material-type=color - so a file that reads back without it reads
	// back colourless.
	for _, g := range m.Resources.ColourGroups {
		colours := make([]string, 0, len(g.Colour))
		for _, c := range g.Colour {
			colours = append(colours, trimDisplayColour(c.Colour))
		}
		groups[g.ID] = colours
	}

	// A slicer export carries neither its geometry nor its colour where the
	// core spec puts them. Both are resolved here rather than in a second
	// reader, so every caller gets the same answer about the same file. See
	// threemf_bambu.go.
	external := componentGeometry(zr, componentPaths(m.Resources.Objects))
	byExtruder := readBambuColours(zr)
	pieces := readBambuPieces(zr)

	parts := make([]Part, 0, len(m.Resources.Objects))
	for _, o := range m.Resources.Objects {
		// A slicer export whose object is several pieces printing in
		// DIFFERENT filaments - a cake topper's brown body with white icing
		// and a red bow - is those pieces, each in its own colour. Merged into
		// the object, the whole topper took the body's colour and printed
		// brown. See threemf_bambu.go.
		if split := piecesOf(external, o, pieces[o.ID]); len(split) > 0 {
			parts = append(parts, split...)
			continue
		}
		// One object whose triangles name SEVERAL colours is several pieces.
		// OpenSCAD writes a module that colours its own children - a white
		// ornament with a gold name inlaid, both inside ornament() - as ONE
		// object, the colour living on each triangle. Read as one part it took
		// the commonest colour, and the name printed white in a white face.
		if split := splitByTriangleColour(groups, o); len(split) > 0 {
			parts = append(parts, split...)
			continue
		}
		tris := trianglesOf(o)
		if len(tris) == 0 {
			// Before giving up: an object with no mesh of its own may be an
			// assembly pointing at one in another file.
			tris = componentTriangles(external, o)
		}
		// Still nothing means an object that is genuinely empty. Write3MF
		// rejects those, so passing one on would produce a file this package
		// cannot read back.
		if len(tris) == 0 {
			continue
		}
		colour := colourFor(groups, o)
		if colour == "" {
			// No material, so ask the slicer's own record of which filament
			// this object prints in.
			colour = byExtruder[o.ID]
		}
		parts = append(parts, Part{
			Name:      partName(o),
			Colour:    colour,
			Triangles: tris,
		})
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("3mf package has no object with geometry")
	}
	return parts, nil
}

// colourFor resolves an object's (pid, pindex) to "#RRGGBB", or "" when it
// references no material or one this file does not define.
func colourFor(groups map[string][]string, o xmlObject) string {
	// The triangles' own material first, when they carry one. See
	// triangleColour for why this is not an edge case.
	if c := triangleColour(groups, o); c != "" {
		return c
	}
	if o.PID == "" || o.PIndex == nil {
		return ""
	}
	colours, ok := groups[o.PID]
	if !ok || *o.PIndex < 0 || *o.PIndex >= len(colours) {
		return ""
	}
	return colours[*o.PIndex]
}

// trianglesOf rebuilds an object's triangles from its indexed vertices.
//
// A triangle referencing a vertex the mesh does not define is skipped rather
// than failing the read: one malformed face in a file an operator uploaded
// should not cost them the other twenty thousand.
func trianglesOf(o xmlObject) []orientation.Triangle {
	verts := o.Mesh.Vertices.Vertex
	out := make([]orientation.Triangle, 0, len(o.Mesh.Triangles.Triangle))
	for _, t := range o.Mesh.Triangles.Triangle {
		if !inRange(t.V1, len(verts)) || !inRange(t.V2, len(verts)) || !inRange(t.V3, len(verts)) {
			continue
		}
		out = append(out, orientation.Triangle{
			V0: orientation.Vec3{X: verts[t.V1].X, Y: verts[t.V1].Y, Z: verts[t.V1].Z},
			V1: orientation.Vec3{X: verts[t.V2].X, Y: verts[t.V2].Y, Z: verts[t.V2].Z},
			V2: orientation.Vec3{X: verts[t.V3].X, Y: verts[t.V3].Y, Z: verts[t.V3].Z},
		})
	}
	return out
}

func inRange(i, n int) bool { return i >= 0 && i < n }

// trimDisplayColour turns a 3MF displaycolor into the "#RRGGBB" Part wants.
//
// The attribute is #RRGGBBAA in files this package writes and #RRGGBB in plenty
// of others; alpha is dropped either way, because a printer has no use for it.
// Anything that is not a colour at all yields "", which reads the same as a part
// that declared none.
func trimDisplayColour(raw string) string {
	hex, ok := normaliseDisplayHex(raw)
	if !ok {
		return ""
	}
	return hex
}

// normaliseDisplayHex accepts "#RRGGBB", "#RRGGBBAA" and either without the
// leading hash.
func normaliseDisplayHex(raw string) (string, bool) {
	h := strings.TrimSpace(raw)
	h = strings.TrimPrefix(h, "#")
	if len(h) == 8 {
		h = h[:6]
	}
	if len(h) != 6 {
		return "", false
	}
	for _, r := range h {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return "", false
		}
	}
	return "#" + strings.ToUpper(h), true
}

// --- the subset of 3dmodel.model this needs -----------------------------------
//
// Field tags carry local names with no namespace, which Go's decoder matches in
// any namespace. That is what makes this read both the core-2015/02 files this
// package writes and the otherwise-identical ones a slicer exports under a
// later namespace.

type xmlModel struct {
	XMLName   xml.Name `xml:"model"`
	Resources struct {
		BaseMaterials []struct {
			ID   string `xml:"id,attr"`
			Base []struct {
				Name          string `xml:"name,attr"`
				DisplayColour string `xml:"displaycolor,attr"`
			} `xml:"base"`
		} `xml:"basematerials"`
		ColourGroups []struct {
			ID     string `xml:"id,attr"`
			Colour []struct {
				Colour string `xml:"color,attr"`
			} `xml:"color"`
		} `xml:"colorgroup"`
		Objects []xmlObject `xml:"object"`
	} `xml:"resources"`
}

type xmlObject struct {
	ID     string `xml:"id,attr"`
	Name   string `xml:"name,attr"`
	PID    string `xml:"pid,attr"`
	PIndex *int   `xml:"pindex,attr"`
	// Components are how the production extension splits a package: the
	// object here is a reference and its mesh lives in another file. A
	// slicer export is always shaped this way.
	Components struct {
		Component []struct {
			Path     string `xml:"path,attr"`
			ObjectID string `xml:"objectid,attr"`
		} `xml:"component"`
	} `xml:"components"`
	Mesh struct {
		Vertices struct {
			Vertex []struct {
				X float64 `xml:"x,attr"`
				Y float64 `xml:"y,attr"`
				Z float64 `xml:"z,attr"`
			} `xml:"vertex"`
		} `xml:"vertices"`
		Triangles struct {
			Triangle []struct {
				V1 int `xml:"v1,attr"`
				V2 int `xml:"v2,attr"`
				V3 int `xml:"v3,attr"`
				// PID and P1 are the triangle's OWN material, which the 3MF
				// materials extension lets override the object's pindex. OpenSCAD
				// writes colour only here - every object says pindex="0", its
				// "Default" base, and each triangle names the real colour.
				PID string `xml:"pid,attr"`
				P1  *int   `xml:"p1,attr"`
			} `xml:"triangle"`
		} `xml:"triangles"`
	} `xml:"mesh"`
}

// componentPaths lists the other model files these objects reference.
func componentPaths(objects []xmlObject) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 2)
	for _, o := range objects {
		for _, c := range o.Components.Component {
			if c.Path == "" || seen[c.Path] {
				continue
			}
			seen[c.Path] = true
			out = append(out, c.Path)
		}
	}
	return out
}

// componentTriangles gathers the geometry an object references in other files.
//
// Transforms are deliberately NOT applied. Every caller here cares about the
// mesh as drawn - its size, its colours, the plate it is merged onto - and the
// placement a slicer recorded is about that slicer's bed, not ours. Merge3MF
// does the positioning for a bed Tensor builds.
func componentTriangles(
	external map[string]map[string]xmlObject, o xmlObject,
) []orientation.Triangle {
	var out []orientation.Triangle
	for _, c := range o.Components.Component {
		objects, ok := external[c.Path]
		if !ok {
			continue
		}
		referenced, ok := objects[c.ObjectID]
		if !ok {
			continue
		}
		out = append(out, trianglesOf(referenced)...)
	}
	return out
}

// partName is what to call this piece in a slicer's object list.
//
// An object in a slicer export carries no name attribute - the name lives in
// model_settings.config beside the extruder - so the id is used rather than an
// empty string, which would make several parts indistinguishable.
func partName(o xmlObject) string {
	if name := strings.TrimSpace(o.Name); name != "" {
		return name
	}
	if o.ID != "" {
		return "object " + o.ID
	}
	return ""
}

// triangleColour is the colour an object's triangles name for themselves, or
// "" when they name none.
//
// OPENSCAD PUTS THE COLOUR HERE AND NOWHERE ELSE. Exporting a coloured model
// (lazy-union, one object per color()), every <object> carries pindex="0" -
// its "Default" base - and each <triangle> carries pid/p1 pointing at the real
// one:
//
//	<object id="2" pid="1" pindex="0">
//	  <triangle v1="0" v2="1" v3="2" pid="1" p1="1" />
//
// Reading the object alone gave every piece the default colour, which is how
// a brown-and-white crossword frame read back as three yellow parts. The 3MF
// materials extension says a triangle's own property overrides the object's,
// so this is the spec being followed, not a special case for one exporter.
//
// The commonest colour wins when the triangles disagree. A Part is one colour
// by definition - Write3MF stamps a single hex on it - and OpenSCAD splits
// each color() into its own object, so within one object they agree.
func triangleColour(groups map[string][]string, o xmlObject) string {
	counts := map[string]int{}
	best, bestN := "", 0
	for _, t := range o.Mesh.Triangles.Triangle {
		if t.P1 == nil {
			continue
		}
		pid := t.PID
		if pid == "" {
			pid = o.PID
		}
		colours, ok := groups[pid]
		if !ok || *t.P1 < 0 || *t.P1 >= len(colours) {
			continue
		}
		c := colours[*t.P1]
		counts[c]++
		if counts[c] > bestN {
			best, bestN = c, counts[c]
		}
	}
	return best
}

// splitByTriangleColour returns one Part per colour when an object's own
// triangles carry more than one, and nil otherwise (no mesh, one colour, or no
// triangle colours at all - those stay on the single-part path above).
//
// A triangle that names no colour of its own takes the object's, so a piece
// is never left without one.
//
// NEVER A PRINT FILE. Cutting one closed mesh's SURFACE apart by colour gives
// open shells - a body with holes where the letters were, and letters that
// are only a floor and walls - which a slicer cannot fill: an ornament's gold
// name sliced at 0.00 g (JOB-117622-4). The split is right for knowing which
// colours a file uses and for a picture. A print file is built from one
// closed solid per colour instead; see MixedColourObjects and
// personalise.RenderColourSolids.
func splitByTriangleColour(groups map[string][]string, o xmlObject) []Part {
	verts := o.Mesh.Vertices.Vertex
	fallback := ""
	if o.PID != "" && o.PIndex != nil {
		if colours, ok := groups[o.PID]; ok && *o.PIndex >= 0 && *o.PIndex < len(colours) {
			fallback = colours[*o.PIndex]
		}
	}
	byColour := map[string][]orientation.Triangle{}
	var order []string
	for _, t := range o.Mesh.Triangles.Triangle {
		if !inRange(t.V1, len(verts)) || !inRange(t.V2, len(verts)) || !inRange(t.V3, len(verts)) {
			continue
		}
		c := fallback
		if t.P1 != nil {
			pid := t.PID
			if pid == "" {
				pid = o.PID
			}
			if colours, ok := groups[pid]; ok && *t.P1 >= 0 && *t.P1 < len(colours) {
				c = colours[*t.P1]
			}
		}
		if _, seen := byColour[c]; !seen {
			order = append(order, c)
		}
		byColour[c] = append(byColour[c], orientation.Triangle{
			V0: orientation.Vec3{X: verts[t.V1].X, Y: verts[t.V1].Y, Z: verts[t.V1].Z},
			V1: orientation.Vec3{X: verts[t.V2].X, Y: verts[t.V2].Y, Z: verts[t.V2].Z},
			V2: orientation.Vec3{X: verts[t.V3].X, Y: verts[t.V3].Y, Z: verts[t.V3].Z},
		})
	}
	if len(order) < 2 {
		return nil
	}
	parts := make([]Part, 0, len(order))
	for _, c := range order {
		parts = append(parts, Part{Name: strings.TrimSpace(partName(o) + " " + c), Colour: c, Triangles: byColour[c]})
	}
	return parts
}

// MixedColourObjects reports whether any object in the package carries more
// than one colour on its own triangles - the shape OpenSCAD writes when a
// module colours its own children, and the one Read3MF has to cut apart.
//
// A caller building a PRINT file must not use Read3MF's parts for such a
// package; see splitByTriangleColour.
func MixedColourObjects(data []byte) bool {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return false
	}
	var raw []byte
	for _, f := range zr.File {
		if !strings.EqualFold(strings.ReplaceAll(f.Name, `\`, "/"), modelPath) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return false
		}
		raw, err = io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return false
		}
		break
	}
	var m xmlModel
	if raw == nil || xml.Unmarshal(raw, &m) != nil {
		return false
	}
	groups := map[string][]string{}
	for _, g := range m.Resources.BaseMaterials {
		for _, b := range g.Base {
			groups[g.ID] = append(groups[g.ID], trimDisplayColour(b.DisplayColour))
		}
	}
	for _, g := range m.Resources.ColourGroups {
		for _, c := range g.Colour {
			groups[g.ID] = append(groups[g.ID], trimDisplayColour(c.Colour))
		}
	}
	for _, o := range m.Resources.Objects {
		if len(splitByTriangleColour(groups, o)) > 1 {
			return true
		}
	}
	return false
}
