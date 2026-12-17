package meshio

// Upgrading a stored 3MF's colours to a colour group, on the way out.
//
// Until 2026-12 Tensor wrote colour as <basematerials>. Bambu Studio 02.07
// reads colour from a file it did not write only out of <m:colorgroup>, so
// every model made before then opens in Bambu with no "Standard 3mf Import
// color" dialog. Rewriting thousands of stored print files to fix that would
// put a different file under every job a printer might be about to print, so
// the stored bytes are left alone and a DOWNLOAD is upgraded instead.
//
// The change is as small as it can be, which is the point: each
// <basematerials id="N"> becomes <m:colorgroup id="N"> and each of its <base>
// becomes an <m:color> with the same colour, in the same order. Ids and
// indexes are kept, so every pid/pindex/p1 in the file means exactly what it
// meant. Geometry, Bambu's config files and every other entry are copied
// through untouched.

import (
	"archive/zip"
	"bytes"
	"io"
	"regexp"
	"strings"
)

var (
	basematerialsOpen  = regexp.MustCompile(`<basematerials(\s[^>]*)?>`)
	basematerialsClose = regexp.MustCompile(`</basematerials\s*>`)
	baseElement        = regexp.MustCompile(`<base\s[^>]*?/?>`)
	displayColourAttr  = regexp.MustCompile(`displaycolor\s*=\s*"([^"]*)"`)
	idAttr             = regexp.MustCompile(`\sid\s*=\s*"([^"]*)"`)
	modelOpen          = regexp.MustCompile(`<model(\s[^>]*)?>`)
)

// UpgradeColourGroups returns data with its basematerials rewritten as colour
// groups, and false when there is nothing to do or it is not safe to do:
// not a 3MF, a file Bambu Studio itself wrote (it carries colour its own way,
// and rewriting a project could only lose something), a file that already
// uses colour groups, or one whose materials hold anything but plain colours.
func UpgradeColourGroups(data []byte) ([]byte, bool) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, false
	}
	var modelFile *zip.File
	for _, f := range zr.File {
		if strings.EqualFold(strings.ReplaceAll(f.Name, `\`, "/"), modelPath) {
			modelFile = f
			break
		}
	}
	if modelFile == nil {
		return nil, false
	}
	rc, err := modelFile.Open()
	if err != nil {
		return nil, false
	}
	raw, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		return nil, false
	}

	upgraded, ok := upgradeModelXML(string(raw))
	if !ok {
		return nil, false
	}

	buf := &bytes.Buffer{}
	zw := zip.NewWriter(buf)
	for _, f := range zr.File {
		if f != modelFile {
			// Copied compressed, byte for byte.
			if err := zw.Copy(f); err != nil {
				return nil, false
			}
			continue
		}
		hdr := f.FileHeader
		hdr.CompressedSize64, hdr.UncompressedSize64, hdr.CRC32 = 0, 0, 0
		hdr.Method = zip.Deflate
		w, err := zw.CreateHeader(&hdr)
		if err != nil {
			return nil, false
		}
		if _, err := w.Write([]byte(upgraded)); err != nil {
			return nil, false
		}
	}
	if err := zw.Close(); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

// upgradeModelXML does the rewrite on 3dmodel.model's text.
func upgradeModelXML(model string) (string, bool) {
	if !strings.Contains(model, "<basematerials") {
		return "", false
	}
	if strings.Contains(model, "colorgroup") || strings.Contains(model, ">BambuStudio-") {
		return "", false
	}

	var out strings.Builder
	rest := model
	converted := 0
	for {
		open := basematerialsOpen.FindStringIndex(rest)
		if open == nil {
			break
		}
		closeAt := basematerialsClose.FindStringIndex(rest[open[1]:])
		if closeAt == nil {
			return "", false
		}
		tag := rest[open[0]:open[1]]
		id := idAttr.FindStringSubmatch(tag)
		if id == nil {
			return "", false
		}
		body := rest[open[1] : open[1]+closeAt[0]]

		// Only plain colours. A <base> is the whole content; anything else in
		// the group (a texture, a composite) means this is not a file to touch.
		leftover := strings.TrimSpace(baseElement.ReplaceAllString(body, ""))
		if leftover != "" {
			return "", false
		}
		bases := baseElement.FindAllString(body, -1)
		if len(bases) == 0 {
			return "", false
		}

		out.WriteString(rest[:open[0]])
		out.WriteString(`<m:colorgroup id="` + id[1] + `">` + "\n")
		for _, b := range bases {
			colour := displayColourAttr.FindStringSubmatch(b)
			if colour == nil {
				return "", false
			}
			hex, ok := normaliseDisplayHex(colour[1])
			if !ok {
				return "", false
			}
			// Opaque, always, as Write3MF does. OpenSCAD writes alpha 00,
			// which is "invisible" read literally.
			out.WriteString(`<m:color color="` + hex + `FF"/>` + "\n")
		}
		out.WriteString("</m:colorgroup>")
		rest = rest[open[1]+closeAt[1]:]
		converted++
	}
	if converted == 0 {
		return "", false
	}
	out.WriteString(rest)
	result := out.String()

	// The m: prefix needs the materials namespace declared on <model>.
	if !strings.Contains(result, `xmlns:m=`) {
		tag := modelOpen.FindString(result)
		if tag == "" {
			return "", false
		}
		declared := strings.TrimSuffix(tag, ">") + ` xmlns:m="` + nsMaterials + `">`
		result = strings.Replace(result, tag, declared, 1)
	}
	return result, true
}
