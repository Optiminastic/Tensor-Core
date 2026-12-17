package meshio

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
)

// oldFormat3MF is a file as Write3MF wrote it before 2026-12: basematerials,
// plus Bambu's config files that say which extruder each part prints on.
func oldFormat3MF(t *testing.T) []byte {
	t.Helper()
	model := `<?xml version="1.0" encoding="UTF-8"?>
<model unit="millimeter" xml:lang="en-US" xmlns="http://schemas.microsoft.com/3dmanufacturing/core/2015/02" xmlns:m="http://schemas.microsoft.com/3dmanufacturing/material/2015/02">
<resources>
<basematerials id="1">
<base name="Colour #FFFFFF" displaycolor="#FFFFFFFF"/>
<base name="Colour #E8B04A" displaycolor="#E8B04AFF"/>
</basematerials>
<object id="2" type="model" pid="1" pindex="0" name="Base"><mesh><vertices><vertex x="0" y="0" z="0"/><vertex x="1" y="0" z="0"/><vertex x="0" y="1" z="0"/><vertex x="0" y="0" z="1"/></vertices><triangles><triangle v1="0" v2="2" v3="1"/><triangle v1="0" v2="1" v3="3"/><triangle v1="0" v2="3" v3="2"/><triangle v1="1" v2="2" v3="3"/></triangles></mesh></object>
<object id="3" type="model" pid="1" pindex="1" name="Name"><mesh><vertices><vertex x="0" y="0" z="0"/><vertex x="1" y="0" z="0"/><vertex x="0" y="1" z="0"/><vertex x="0" y="0" z="1"/></vertices><triangles><triangle v1="0" v2="2" v3="1"/><triangle v1="0" v2="1" v3="3"/><triangle v1="0" v2="3" v3="2"/><triangle v1="1" v2="2" v3="3"/></triangles></mesh></object>
</resources>
<build><item objectid="2"/><item objectid="3"/></build>
</model>`
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string]string{
		"3D/3dmodel.model":                 model,
		"Metadata/model_settings.config":   `<config><object id="2"><metadata key="extruder" value="1"/></object></config>`,
		"Metadata/project_settings.config": `{"filament_colour": ["#FFFFFF", "#E8B04A"]}`,
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func entry(t *testing.T, data []byte, name string) string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if f.Name == name {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			return string(b)
		}
	}
	t.Fatalf("no %s", name)
	return ""
}

// A model made before the switch must download as one Bambu Studio 02.07
// reads colour from, with the same colours on the same parts.
func TestAnOldFileDownloadsWithAColourGroup(t *testing.T) {
	old := oldFormat3MF(t)
	upgraded, ok := UpgradeColourGroups(old)
	if !ok {
		t.Fatal("an old-format file was not upgraded")
	}
	model := entry(t, upgraded, "3D/3dmodel.model")
	for _, want := range []string{`<m:colorgroup id="1">`, `<m:color color="#FFFFFFFF"/>`, `<m:color color="#E8B04AFF"/>`} {
		if !strings.Contains(model, want) {
			t.Errorf("upgraded model is missing %s", want)
		}
	}
	if strings.Contains(model, "basematerials") {
		t.Error("basematerials left behind")
	}
	// Everything else passes through untouched.
	if entry(t, upgraded, "Metadata/model_settings.config") != entry(t, old, "Metadata/model_settings.config") {
		t.Error("model_settings.config changed")
	}

	before, err := Read3MF(old)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Read3MF(upgraded)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatalf("%d parts before, %d after", len(before), len(after))
	}
	for i := range before {
		if before[i].Colour != after[i].Colour || len(before[i].Triangles) != len(after[i].Triangles) {
			t.Errorf("part %d: %s/%d became %s/%d", i, before[i].Colour, len(before[i].Triangles),
				after[i].Colour, len(after[i].Triangles))
		}
	}
}

// A new file, an STL and a Bambu Studio project are left exactly as stored.
func TestOnlyOldFormatFilesAreUpgraded(t *testing.T) {
	fresh, err := Write3MF([]Part{{Name: "Base", Colour: "#FFFFFF", Triangles: tetra()}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := UpgradeColourGroups(fresh); ok {
		t.Error("a file already in colour groups was rewritten")
	}
	if _, ok := UpgradeColourGroups([]byte("solid x\nendsolid x\n")); ok {
		t.Error("an STL was rewritten")
	}
	bambu := strings.Replace(entry(t, oldFormat3MF(t), "3D/3dmodel.model"), "<resources>",
		`<metadata name="Application">BambuStudio-02.08.02.61</metadata><resources>`, 1)
	if _, ok := upgradeModelXML(bambu); ok {
		t.Error("a Bambu Studio project was rewritten")
	}
}

func TestMixedColourObjectsSpotsAMeshColouredPerTriangle(t *testing.T) {
	tri := `<vertices><vertex x="0" y="0" z="0"/><vertex x="1" y="0" z="0"/><vertex x="0" y="1" z="0"/><vertex x="0" y="0" z="1"/></vertices>`
	mixed := `<?xml version="1.0"?><model xmlns="http://schemas.microsoft.com/3dmanufacturing/core/2015/02" xmlns:m="http://schemas.microsoft.com/3dmanufacturing/material/2015/02"><resources>` +
		`<m:colorgroup id="1"><m:color color="#FFFFFFFF"/><m:color color="#E8B04AFF"/></m:colorgroup>` +
		`<object id="2" type="model" pid="1" pindex="0"><mesh>` + tri +
		`<triangles><triangle v1="0" v2="2" v3="1" pid="1" p1="0"/><triangle v1="0" v2="1" v3="3" pid="1" p1="1"/></triangles></mesh></object>` +
		`</resources><build><item objectid="2"/></build></model>`
	single := `<?xml version="1.0"?><model xmlns="http://schemas.microsoft.com/3dmanufacturing/core/2015/02" xmlns:m="http://schemas.microsoft.com/3dmanufacturing/material/2015/02"><resources>` +
		`<m:colorgroup id="1"><m:color color="#FFFFFFFF"/></m:colorgroup>` +
		`<object id="2" type="model" pid="1" pindex="0"><mesh>` + tri +
		`<triangles><triangle v1="0" v2="2" v3="1"/><triangle v1="0" v2="1" v3="3"/></triangles></mesh></object>` +
		`</resources><build><item objectid="2"/></build></model>`
	if !MixedColourObjects(zipModel(t, mixed)) {
		t.Error("a mesh with two colours on its triangles was not spotted")
	}
	if MixedColourObjects(zipModel(t, single)) {
		t.Error("a one-colour mesh was reported as mixed")
	}
	if MixedColourObjects([]byte("not a zip")) {
		t.Error("garbage was reported as mixed")
	}
}
