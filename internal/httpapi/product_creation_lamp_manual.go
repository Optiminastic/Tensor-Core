package httpapi

// The manual form of the Night Lamp and the 3D Moon Lamp: the photo, the
// words and (for the moon) the size entered by the operator instead of read
// from an order - for a customer who sent a new photo or a different text by
// message, or a lamp made with no order at all.
//
// With from_order=true the order is read first and only what was sent
// replaces it; otherwise the order number, if any, only names the file.
//
// The Night Lamp is built here, in the request. The moon's 3MF is built on
// the worker (product_creation_moon.go), which has no access to this request:
// so an uploaded photo is stored under product-creation/uploads/ and the
// stored line names it as tensor-upload:<hash>, which only this code reads.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/meshio"
	"github.com/Optiminastic/tensor-core/internal/moonlamp"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// uploadedPhotoScheme marks a photo the operator uploaded, stored by Tensor.
const uploadedPhotoScheme = "tensor-upload:"

// uploadedPhotoHash is what may follow the scheme: nothing that could name
// any other object in storage.
var uploadedPhotoHash = regexp.MustCompile(`^[0-9a-f]{32}$`)

func uploadedPhotoKey(hash string) string { return "product-creation/uploads/" + hash + ".jpg" }

// storeUploadedPhoto keeps a decoded upload as a JPEG, named by its content,
// and returns its tensor-upload: reference.
func (s *Server) storeUploadedPhoto(ctx context.Context, img image.Image) (string, error) {
	if s.storage == nil {
		return "", fmt.Errorf("object storage is not configured on this service")
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		return "", fmt.Errorf("could not encode the photo")
	}
	sum := sha256.Sum256(buf.Bytes())
	hash := hex.EncodeToString(sum[:16])
	if err := s.storage.Put(ctx, uploadedPhotoKey(hash), bytes.NewReader(buf.Bytes()),
		int64(buf.Len()), "image/jpeg"); err != nil {
		return "", fmt.Errorf("could not store the photo")
	}
	return uploadedPhotoScheme + hash, nil
}

// loadLampPhoto reads the photo a lamp line names: a customer's https link,
// or a tensor-upload: reference to one the operator uploaded.
func (s *Server) loadLampPhoto(ctx context.Context, ref string) (image.Image, error) {
	hash, uploaded := strings.CutPrefix(ref, uploadedPhotoScheme)
	if !uploaded {
		return fetchPhoto(ctx, ref)
	}
	if !uploadedPhotoHash.MatchString(hash) {
		return nil, fmt.Errorf("the uploaded photo reference is not valid")
	}
	if s.storage == nil {
		return nil, fmt.Errorf("object storage is not configured on this service")
	}
	obj, err := s.storage.Get(ctx, uploadedPhotoKey(hash))
	if err != nil {
		return nil, fmt.Errorf("the uploaded photo could not be read; upload it again")
	}
	defer func() { _ = obj.Body.Close() }()
	img, _, err := image.Decode(obj.Body)
	if err != nil {
		return nil, fmt.Errorf("the uploaded photo could not be read; upload it again")
	}
	return img, nil
}

// lampInputs is what one lamp is made from.
type lampInputs struct {
	// name is the order number the file is named for, or CUSTOM.
	name string
	// size is the moon's size in inches; 0 for the Night Lamp.
	size int
	// photo is an https link or a tensor-upload: reference; empty is no photo.
	photo string
	// upload is a photo uploaded with this request, not yet stored.
	upload image.Image
	text   string
}

// lampForm reads the manual form, the order first when from_order=true.
// moon says which lamp: the moon takes a size, the Night Lamp does not.
func (s *Server) lampForm(c *gin.Context, moon bool) (lampInputs, bool) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxUploadedPhotoBytes+(1<<20))
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		detail(c, http.StatusUnprocessableEntity, "The uploaded photo could not be read; send a smaller photo.")
		return lampInputs{}, false
	}
	in := lampInputs{name: "CUSTOM"}
	number := strings.TrimSpace(c.PostForm("order_number"))
	if number != "" && c.PostForm("from_order") == "true" {
		order, ok := s.secretFrameOrder(c, number)
		if !ok {
			return lampInputs{}, false
		}
		var problem string
		if moon {
			var size moonlamp.Size
			size, in.photo, in.text, problem = moonLampFields(order)
			in.size = size.Inches
		} else {
			in.photo, in.text, problem = nightLampOrderFields(order)
		}
		if problem != "" {
			detail(c, http.StatusUnprocessableEntity, problem)
			return lampInputs{}, false
		}
		in.name = order.OrderNumber
	} else if number != "" {
		in.name = safeFilePart(number)
	}
	if text := strings.TrimSpace(c.PostForm("text")); text != "" {
		in.text = text
	}
	if len([]rune(in.text)) > maxLampText {
		detail(c, http.StatusUnprocessableEntity,
			fmt.Sprintf("The lamp's text is %d characters; at most %d fit on the moon.", len([]rune(in.text)), maxLampText))
		return lampInputs{}, false
	}
	if moon {
		if raw := strings.TrimSpace(c.PostForm("size")); raw != "" {
			n, err := strconv.Atoi(strings.TrimSuffix(strings.ToLower(raw), "in"))
			if _, ok := moonlamp.SizeForSKU(fmt.Sprintf("3DMS01-%dP", n)); err != nil || !ok {
				detail(c, http.StatusUnprocessableEntity, "The size must be 4, 5 or 6 inch.")
				return lampInputs{}, false
			}
			in.size = n
		}
		if in.size == 0 {
			detail(c, http.StatusUnprocessableEntity, "Choose the moon's size: 4, 5 or 6 inch.")
			return lampInputs{}, false
		}
	}
	if header, err := c.FormFile("image_1"); err == nil {
		if header.Size > maxUploadedPhotoBytes {
			detail(c, http.StatusUnprocessableEntity, "The photo is larger than 15 MB.")
			return lampInputs{}, false
		}
		if in.upload, err = decodeUpload(header); err != nil {
			detail(c, http.StatusUnprocessableEntity, "The photo is not a JPEG, PNG, WebP or HEIC image.")
			return lampInputs{}, false
		}
		in.photo = ""
	}
	if !moon && in.upload == nil && in.photo == "" {
		detail(c, http.StatusUnprocessableEntity, "Upload the photo for the night lamp.")
		return lampInputs{}, false
	}
	return in, true
}

// nightLampOrderFields is nightLampFields without the refusal of an order
// that has no photo: the manual form can bring one.
func nightLampOrderFields(order gen.Order) (photo, text, problem string) {
	photo, text, problem = nightLampFields(order)
	if problem != "" && strings.Contains(problem, "has no photo") {
		return "", "", ""
	}
	return photo, text, problem
}

// lampPhoto is the photo a lamp is drawn with: the upload, or the one named.
func (s *Server) lampPhoto(c *gin.Context, in lampInputs) (image.Image, bool) {
	if in.upload != nil || in.photo == "" {
		return in.upload, true
	}
	img, err := s.loadLampPhoto(c.Request.Context(), in.photo)
	if err != nil {
		detail(c, http.StatusBadGateway, fmt.Sprintf("Could not load the photo: %v", err))
		return nil, false
	}
	return img, true
}

// lampSummary is what a lamp was made from, sent back in X-Moon-Lamp. For
// the moon, photo_ref is what the 3MF build must be asked with.
type lampSummary struct {
	Order    string `json:"order"`
	Size     int    `json:"size,omitempty"`
	Text     string `json:"text"`
	HasPhoto bool   `json:"has_photo"`
	PhotoRef string `json:"photo_ref,omitempty"`
}

func writeLampSummary(c *gin.Context, sum lampSummary) {
	if raw, err := json.Marshal(sum); err == nil {
		c.Header("X-Moon-Lamp", string(raw))
	}
}

// nightLampUploaded is the Night Lamp's manual form: png or 3mf, built here.
func (s *Server) nightLampUploaded(c *gin.Context) {
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return
	}
	format := strings.ToLower(strings.TrimSpace(c.PostForm("format")))
	if format == "" {
		format = "png"
	}
	if format != "png" && format != "3mf" {
		detail(c, http.StatusUnprocessableEntity, "Format must be one of: png, 3mf.")
		return
	}
	in, ok := s.lampForm(c, false)
	if !ok {
		return
	}
	photo, ok := s.lampPhoto(c, in)
	if !ok {
		return
	}
	lamp, err := moonlamp.Build(photo, in.text, "")
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not compose the moon picture.")
		return
	}
	var out []byte
	contentType, name := "image/png", fmt.Sprintf("%s_moon_lamp.preview.png", in.name)
	if format == "3mf" {
		out, err = meshio.Write3MF([]meshio.Part{{
			Name: "Moon lamp " + in.name, Colour: "#FFFFFF", Material: "PLA", Triangles: lamp.Solid(),
		}})
		contentType, name = "model/3mf", fmt.Sprintf("%s_moon_lamp.3mf", in.name)
	} else {
		out, err = lamp.Preview()
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not build the night lamp.")
		return
	}
	writeLampSummary(c, lampSummary{Order: in.name, Text: in.text, HasPhoto: true})
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, name))
	c.Data(http.StatusOK, contentType, out)
}

// moonLampUploaded is the 3D Moon Lamp's manual preview. An uploaded photo
// is stored, and its reference sent back, for the 3MF build to use.
func (s *Server) moonLampUploaded(c *gin.Context) {
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return
	}
	in, ok := s.lampForm(c, true)
	if !ok {
		return
	}
	photo, ok := s.lampPhoto(c, in)
	if !ok {
		return
	}
	ref := in.photo
	if in.upload != nil {
		var err error
		if ref, err = s.storeUploadedPhoto(c.Request.Context(), in.upload); err != nil {
			detail(c, http.StatusInternalServerError, "Could not keep the photo for the 3MF build: "+err.Error()+".")
			return
		}
	}
	m, err := moonlamp.BuildWith(moonlamp.Sized(), photo, in.text, "")
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not compose the moon picture.")
		return
	}
	png, err := m.Preview()
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not draw the moon.")
		return
	}
	size, _ := moonlamp.SizeForSKU(fmt.Sprintf("3DMS01-%dP", in.size))
	writeLampSummary(c, lampSummary{Order: in.name, Size: in.size, Text: in.text, HasPhoto: photo != nil, PhotoRef: ref})
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, size.Filename(in.name, "preview.png")))
	c.Data(http.StatusOK, "image/png", png)
}

// moonManualRequest is the 3MF build of a manual moon: what the preview was
// made from, as its X-Moon-Lamp header gave it back.
type moonManualRequest struct {
	Size     int    `json:"size"`
	Text     string `json:"text"`
	PhotoRef string `json:"photo_ref"`
}

// startManualMoonBuild records a moon built from typed values as a stored
// line, so the worker builds it the way it builds an order's.
func (s *Server) startManualMoonBuild(c *gin.Context, orderNumber string, m moonManualRequest) {
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return
	}
	sku := fmt.Sprintf("3DMS01-%dP", m.Size)
	if _, ok := moonlamp.SizeForSKU(sku); !ok {
		detail(c, http.StatusUnprocessableEntity, "The size must be 4, 5 or 6 inch.")
		return
	}
	text := strings.TrimSpace(m.Text)
	if len([]rune(text)) > maxLampText {
		detail(c, http.StatusUnprocessableEntity,
			fmt.Sprintf("The lamp's text is %d characters; at most %d fit on the moon.", len([]rune(text)), maxLampText))
		return
	}
	ref := strings.TrimSpace(m.PhotoRef)
	if hash, uploaded := strings.CutPrefix(ref, uploadedPhotoScheme); uploaded && !uploadedPhotoHash.MatchString(hash) ||
		!uploaded && ref != "" && !strings.HasPrefix(ref, "https://") {
		detail(c, http.StatusUnprocessableEntity, "That photo reference is not valid; build the preview again.")
		return
	}
	var props []production.LineProp
	if ref != "" {
		props = append(props, production.LineProp{Name: "file-1", Value: ref})
	}
	if text != "" {
		props = append(props, production.LineProp{Name: "text-moon", Value: text})
	}
	line := production.LineItem{SKU: &sku, ProductName: "3D Moon Lamp", Quantity: 1, Properties: props}
	raw, err := json.Marshal([]production.LineItem{line})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not record the values.")
		return
	}
	number := manualOrderNumber
	if n := safeFilePart(strings.TrimSpace(orderNumber)); n != "" {
		number = n
	}
	b, status, problem := s.queueManualBuild(c.Request.Context(), manualBuildArgs{
		brand: slug, orderNumber: number, product: moonLampProduct,
		variant: "manual-" + manualVariant(sku, props), line: raw, requestedBy: currentUserID(c),
	})
	if problem != "" {
		detail(c, status, problem)
		return
	}
	c.JSON(status, buildDTO(b))
}
