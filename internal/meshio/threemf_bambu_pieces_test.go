package meshio

// A Bambu Studio object made of parts in different filaments reads as those
// parts, each in its own colour.

import (
	"archive/zip"
	"bytes"
	"testing"
)

const piecesTriangle = `<mesh><vertices><vertex x="0" y="0" z="0"/><vertex x="1" y="0" z="0"/><vertex x="0" y="1" z="0"/></vertices>` +
	`<triangles><triangle v1="0" v2="1" v3="2"/></triangles></mesh>`

// bambuToppers builds the shape of a designer's cake topper file: one object
// of two parts, the object on extruder 1 and the second part on extruder 2.
func bambuToppers(t *testing.T, secondExtruder string) []byte {
	t.Helper()
	files := map[string]string{
		"3D/3dmodel.model": `<?xml version="1.0" encoding="UTF-8"?>
<model unit="millimeter" xmlns="http://schemas.microsoft.com/3dmanufacturing/core/2015/02" xmlns:p="http://schemas.microsoft.com/3dmanufacturing/production/2015/06">
 <resources><object id="1001" type="model"><components>
  <component p:path="/3D/Objects/object_1.model" objectid="1"/>
  <component p:path="/3D/Objects/object_1.model" objectid="2"/>
 </components></object></resources>
 <build><item objectid="1001"/></build>
</model>`,
		"3D/Objects/object_1.model": `<?xml version="1.0" encoding="UTF-8"?>
<model unit="millimeter" xmlns="http://schemas.microsoft.com/3dmanufacturing/core/2015/02"><resources>
 <object id="1" type="model">` + piecesTriangle + `</object>
 <object id="2" type="model">` + piecesTriangle + `</object>
</resources></model>`,
		"Metadata/model_settings.config": `<?xml version="1.0" encoding="UTF-8"?>
<config><object id="1001"><metadata key="name" value="topper"/><metadata key="extruder" value="1"/>
 <part id="1" subtype="normal_part"><metadata key="name" value="brown body"/><metadata key="extruder" value="1"/></part>
 <part id="2" subtype="normal_part"><metadata key="name" value="white, 2 layers"/><metadata key="extruder" value="` + secondExtruder + `"/></part>
</object></config>`,
		"Metadata/project_settings.config": `{"filament_colour": ["#9A6450", "#FFFFFF"]}`,
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBambuPartsInDifferentFilamentsReadAsTheirOwnColours(t *testing.T) {
	parts, err := Read3MF(bambuToppers(t, "2"))
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 {
		t.Fatalf("got %d parts, want the body and the icing apart", len(parts))
	}
	if parts[0].Name != "brown body" || parts[0].Colour != "#9A6450" {
		t.Errorf("body = %q %q", parts[0].Name, parts[0].Colour)
	}
	if parts[1].Name != "white, 2 layers" || parts[1].Colour != "#FFFFFF" {
		t.Errorf("icing = %q %q", parts[1].Name, parts[1].Colour)
	}
}

func TestBambuPartsInOneFilamentStillReadAsOneObject(t *testing.T) {
	parts, err := Read3MF(bambuToppers(t, "1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 1 || parts[0].Colour != "#9A6450" || len(parts[0].Triangles) != 2 {
		t.Errorf("got %d parts (%v), want the one object as before", len(parts), parts)
	}
}
