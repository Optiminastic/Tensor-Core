package httpapi

// A self-coloured piece prints in the colour the file paints it FOR THIS ORDER.
//
// A file flagged "declares its own colours" names its pieces through literals -
// BODY_COLOR = "#1F4FA8" - and Tensor rendered each piece and stamped that
// literal on it. That is right for a file whose colours never change (Family
// Heart's TOP_COLOR) and wrong for one that works them out of the order. The
// Family Crossword Frame takes `color_scheme = "Red & White"` and paints its
// body color(BASE_COL), but its literals say blue: every frame printed blue and
// white whatever scheme was bought, and the old fix was one template per
// colourway, which the 30-SKU storefront cannot use.
//
// So a piece read from such a file is rendered as a 3MF rather than an STL -
// same arguments, same single PART - and OpenSCAD writes the colour the file's
// own color() call produced. When that is exactly one real colour it wins over
// the literal; anything else (no colour, OpenSCAD's default yellow, several
// colours in one piece) keeps the literal, which is what printed before.

import (
	"context"
	"fmt"
	"strings"

	"github.com/Optiminastic/tensor-core/internal/meshio"
	"github.com/Optiminastic/tensor-core/internal/obs"
	"github.com/Optiminastic/tensor-core/internal/orientation"
	"github.com/Optiminastic/tensor-core/internal/personalise"
)

// renderPiece renders one piece and, for a piece read from a self-coloured
// file, the colour the file painted it. painted is "" when the piece's
// configured colour stands.
func (s *Server) renderPiece(
	ctx context.Context, template string, args map[string]string, part colourPart,
) (mesh orientation.Mesh, painted string, err error) {
	if !part.FromFile {
		stl, err := s.renderer.RenderSTL(ctx, template, args)
		if err != nil {
			return orientation.Mesh{}, "", err
		}
		mesh, err := meshFromSTL(stl)
		if err != nil {
			return orientation.Mesh{}, "", fmt.Errorf("read the model: %w", err)
		}
		return mesh, "", nil
	}

	data, err := s.renderer.Render3MF(ctx, template, args)
	if err != nil {
		return orientation.Mesh{}, "", err
	}
	objects, err := meshio.Read3MF(data)
	if err != nil {
		return orientation.Mesh{}, "", fmt.Errorf("read the coloured model: %w", err)
	}
	for _, o := range objects {
		mesh.Triangles = append(mesh.Triangles, o.Triangles...)
	}
	painted = paintedPieceColour(objects)
	if painted != "" && !strings.EqualFold(painted, part.Hex) {
		obs.FromContext(ctx).Info("piece painted by the file, not its literal",
			"template", template, "piece", part.Name, "literal", part.Hex, "painted", painted)
	}
	return mesh, painted, nil
}

// paintedPieceColour is the one colour a rendered piece was painted, or "".
//
// OpenSCAD's default yellow means geometry no color() reached - the file did
// not choose it - so it is not an answer. Two different real colours in one
// piece cannot be one filament, so neither is.
func paintedPieceColour(objects []meshio.Part) string {
	found := ""
	for _, o := range objects {
		c := strings.ToUpper(strings.TrimSpace(o.Colour))
		if len(c) != 7 || c[0] != '#' || c == openSCADDefaultColour {
			continue
		}
		if found != "" && found != c {
			return ""
		}
		found = c
	}
	return found
}

// nonTextVariables is every variable the template declares as true/false or a
// number, lower-cased - the ones a colour NAME must never be written into.
// Nil when the file cannot be read, which excludes nothing: the behaviour
// before this existed.
func (s *Server) nonTextVariables(ctx context.Context, template string) map[string]bool {
	if s.renderer == nil || strings.TrimSpace(template) == "" {
		return nil
	}
	source, err := s.renderer.Source(ctx, template)
	if err != nil || len(source) == 0 {
		return nil
	}
	return nonTextParams(personalise.DeclaredParams(source))
}

// nonTextParams picks the flags and numbers out of a file's declarations.
func nonTextParams(params []personalise.Param) map[string]bool {
	out := map[string]bool{}
	for _, p := range params {
		v := strings.ToLower(strings.TrimSpace(p.Default))
		if p.Type == personalise.ParamNumber || v == "true" || v == "false" {
			out[strings.ToLower(strings.TrimSpace(p.Name))] = true
		}
	}
	return out
}
