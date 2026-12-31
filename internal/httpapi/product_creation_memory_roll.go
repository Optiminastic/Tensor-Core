package httpapi

import (
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/gin-gonic/gin"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/memoryroll"
	"github.com/Optiminastic/tensor-core/internal/photoframe"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// The store's names for the Memory Roll's inputs (Globo options), as
// normalisePropKey reads them. The photo count's key carries the store's own
// typo, "numbner-of-photos"; the spelled form is read too.
const (
	mrSKU         = "MR"
	mrKeyColour   = "color swatch"
	mrKeyName1    = "first name"
	mrKeyName2    = "second name"
	mrKeyCount    = "numbner of photos"
	mrKeyCountFix = "number of photos"
)

func mrPhotoKey(n int) string { return fmt.Sprintf("photo %d", n) }

// The words under each photo and on the last frame. The store writes photo
// 1's as "photo-one-bottom-text" and the others with digits
// ("photo-2-bottom-text"); both spellings are read for every photo.
const mrKeyEnd = "last message on roll"

var mrNumberWords = [memoryroll.MaxPhotos]string{"one", "two", "three", "four", "five", "six", "seven", "eight"}

// mrCaptionIndex is the photo (from 0) a caption key belongs to, or -1.
func mrCaptionIndex(key string) int {
	for n := 1; n <= memoryroll.MaxPhotos; n++ {
		if key == fmt.Sprintf("photo %d bottom text", n) || key == "photo "+mrNumberWords[n-1]+" bottom text" {
			return n - 1
		}
	}
	return -1
}

// memoryRollRequest is the JSON form: an order, and what the operator changed.
type memoryRollRequest struct {
	OrderNumber string                             `json:"order_number"`
	Format      string                             `json:"format"`
	Colour      string                             `json:"colour"`
	Name1       string                             `json:"name_1"`
	Name2       string                             `json:"name_2"`
	Capitals    bool                               `json:"capitals"`
	End         string                             `json:"end"`
	Captions    []string                           `json:"captions"`
	Photos      [memoryroll.MaxPhotos]*photoAdjust `json:"photos"`
}

// memoryRollSummary is what was used, sent back in X-Memory-Roll.
type memoryRollSummary struct {
	Order        string   `json:"order"`
	Colour       string   `json:"colour"`
	ColourName   string   `json:"colour_name"`
	Lids         string   `json:"lids"`
	Tab          string   `json:"tab"`
	Name1        string   `json:"name_1"`
	Name2        string   `json:"name_2"`
	Photos       int      `json:"photos"`
	StripMM      int      `json:"strip_mm"`
	Pieces       int      `json:"pieces"`
	PhotoQuality []string `json:"photo_quality"`
}

// mrOrderValues are the inputs one order carries.
type mrOrderValues struct {
	colour, name1, name2 string
	count                int
	photos               [memoryroll.MaxPhotos]string
	// captions are the words under each photo; end is the last frame's.
	captions [memoryroll.MaxPhotos]string
	end      string
}

// mrChoices are the operator's values; empty means the order's.
type mrChoices struct {
	colour, name1, name2, end string
	capitals                  bool
	count                     int
	captions                  []string
}

// memoryRoll builds a Memory Roll's print file: the film strip on A3 and the
// can's sticker on A4, from an order (JSON) or from values and photos the
// operator gives (multipart).
func (s *Server) memoryRoll(c *gin.Context) {
	if strings.HasPrefix(c.ContentType(), "multipart/") {
		s.memoryRollUploaded(c)
		return
	}
	var req memoryRollRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.OrderNumber) == "" {
		detail(c, http.StatusUnprocessableEntity, "Enter the order number.")
		return
	}
	format, ok := secretFrameFormat(c, req.Format)
	if !ok {
		return
	}
	order, ok := s.secretFrameOrder(c, req.OrderNumber)
	if !ok {
		return
	}
	values, problem := mrValues(order)
	if problem != "" {
		detail(c, http.StatusUnprocessableEntity, problem)
		return
	}
	choice := mrChoices{colour: req.Colour, name1: req.Name1, name2: req.Name2,
		end: req.End, capitals: req.Capitals, captions: req.Captions}
	roll, ok := memoryRollChoices(c, values, choice, [memoryroll.MaxPhotos]image.Image{})
	if !ok {
		return
	}
	if !fetchMemoryRollPhotos(c, values, &roll, [memoryroll.MaxPhotos]image.Image{}) {
		return
	}
	for i := range roll.Photos {
		applyAdjust(&roll.Photos[i], req.Photos[i])
	}
	writeMemoryRoll(c, roll, format, order.OrderNumber)
}

// memoryRollUploaded is the manual form. With from_order=true the order is
// read and only what was sent replaces it; otherwise the order number, if
// any, only labels the pages.
func (s *Server) memoryRollUploaded(c *gin.Context) {
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, memoryroll.MaxPhotos*maxUploadedPhotoBytes+(1<<20))
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		detail(c, http.StatusUnprocessableEntity, "The uploaded photos could not be read; send smaller photos.")
		return
	}
	format, ok := secretFrameFormat(c, c.PostForm("format"))
	if !ok {
		return
	}
	var values mrOrderValues
	name := "CUSTOM"
	if n := strings.TrimSpace(c.PostForm("order_number")); n != "" && c.PostForm("from_order") == "true" {
		order, ok := s.secretFrameOrder(c, n)
		if !ok {
			return
		}
		v, problem := mrValues(order)
		if problem != "" {
			detail(c, http.StatusUnprocessableEntity, problem)
			return
		}
		values, name = v, order.OrderNumber
	} else if n != "" {
		name = n
	}
	var uploads [memoryroll.MaxPhotos]image.Image
	for i := range uploads {
		header, err := c.FormFile(fmt.Sprintf("image_%d", i+1))
		if err != nil {
			continue
		}
		if header.Size > maxUploadedPhotoBytes {
			detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("Photo %d is larger than 15 MB.", i+1))
			return
		}
		img, err := decodeUpload(header)
		if err != nil {
			detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("Photo %d is not a JPEG, PNG, WebP or HEIC image.", i+1))
			return
		}
		uploads[i] = img
	}
	count, _ := strconv.Atoi(strings.TrimSpace(c.PostForm("photos")))
	choice := mrChoices{colour: c.PostForm("colour"), name1: c.PostForm("name_1"), name2: c.PostForm("name_2"),
		end: c.PostForm("end"), capitals: c.PostForm("capitals") == "true", count: count, captions: c.PostFormArray("caption")}
	roll, ok := memoryRollChoices(c, values, choice, uploads)
	if !ok {
		return
	}
	if !fetchMemoryRollPhotos(c, values, &roll, uploads) {
		return
	}
	for i := range roll.Photos {
		applyAdjust(&roll.Photos[i], formAdjust(c, fmt.Sprintf("photo%d", i+1)))
	}
	writeMemoryRoll(c, roll, format, name)
}

// mrValues reads the Memory Roll line of an order: the line whose SKU is MR,
// or failing that the one carrying a can colour and photo 1.
func mrValues(order gen.Order) (mrOrderValues, string) {
	var lines []production.LineItem
	if err := json.Unmarshal(order.LineItems, &lines); err != nil {
		return mrOrderValues{}, "This order's line items could not be read."
	}
	var fallback *mrOrderValues
	for _, li := range lines {
		v := mrOrderValues{}
		for _, p := range li.Properties {
			value := strings.TrimSpace(p.Value)
			switch key := normalisePropKey(p.Name); key {
			case mrKeyColour:
				v.colour = value
			case mrKeyName1:
				v.name1 = value
			case mrKeyName2:
				v.name2 = value
			case mrKeyCount, mrKeyCountFix:
				v.count = leadingNumber(value)
			case mrKeyEnd:
				v.end = value
			default:
				if i := mrCaptionIndex(key); i >= 0 {
					v.captions[i] = value
					continue
				}
				for n := 1; n <= memoryroll.MaxPhotos; n++ {
					if key == mrPhotoKey(n) {
						v.photos[n-1] = value
					}
				}
			}
		}
		if li.SKU != nil && isMRSKU(*li.SKU) {
			return v, ""
		}
		if fallback == nil && v.colour != "" && v.photos[0] != "" {
			fallback = &v
		}
	}
	if fallback != nil {
		return *fallback, ""
	}
	return mrOrderValues{}, fmt.Sprintf("Order %s has no Memory Roll.", order.OrderNumber)
}

func isMRSKU(sku string) bool {
	sku = strings.ToUpper(strings.TrimSpace(sku))
	return sku == mrSKU || strings.HasPrefix(sku, mrSKU+"-")
}

// leadingNumber reads "8 Photo" as 8; 0 when there is no number.
func leadingNumber(s string) int {
	end := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsDigit(r) })
	if end < 0 {
		end = len(s)
	}
	n, _ := strconv.Atoi(s[:end])
	return n
}

// memoryRollChoices settles the colour, names and the number of photos: the
// operator's value when given, else the order's. With no count anywhere, it
// is the number of photos the order and the uploads hold.
func memoryRollChoices(c *gin.Context, v mrOrderValues, ch mrChoices, uploads [memoryroll.MaxPhotos]image.Image) (memoryroll.Roll, bool) {
	var roll memoryroll.Roll
	given := strings.TrimSpace(firstNonEmpty(ch.colour, v.colour))
	if given == "" {
		detail(c, http.StatusUnprocessableEntity, "Choose the colour of the can: none was given, and the order has none.")
		return roll, false
	}
	e, ok := memoryroll.FindEdition(given)
	if !ok {
		detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("Colour %q is not Red, Pink or Golden (Option 1, 2 or 3).", given))
		return roll, false
	}
	roll.Edition = e
	roll.Name1 = strings.TrimSpace(firstNonEmpty(ch.name1, v.name1))
	roll.Name2 = strings.TrimSpace(firstNonEmpty(ch.name2, v.name2))
	if roll.Name1 == "" || roll.Name2 == "" {
		detail(c, http.StatusUnprocessableEntity, "Enter both names: the sticker prints them one above the other.")
		return roll, false
	}
	count := ch.count
	if count == 0 {
		count = v.count
	}
	if count == 0 {
		for i := range uploads {
			if uploads[i] != nil || v.photos[i] != "" {
				count = i + 1
			}
		}
	}
	if count < memoryroll.MinPhotos || count > memoryroll.MaxPhotos {
		detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("A Memory Roll has %d to %d photos, not %d.",
			memoryroll.MinPhotos, memoryroll.MaxPhotos, count))
		return roll, false
	}
	roll.Photos = make([]photoframe.Photo, count)
	roll.Capitals = ch.capitals
	roll.End = firstNonEmpty(strings.TrimSpace(ch.end), v.end)
	roll.Captions = make([]string, count)
	for i := range roll.Captions {
		if i < len(ch.captions) {
			roll.Captions[i] = strings.TrimSpace(ch.captions[i])
		}
		if roll.Captions[i] == "" {
			roll.Captions[i] = v.captions[i]
		}
	}
	return roll, true
}

// fetchMemoryRollPhotos fills every photo: an upload when given, else the
// order's link, the downloads at once.
func fetchMemoryRollPhotos(c *gin.Context, v mrOrderValues, roll *memoryroll.Roll, uploads [memoryroll.MaxPhotos]image.Image) bool {
	for i := range roll.Photos {
		if uploads[i] == nil && v.photos[i] == "" {
			detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("There is no photo %d: upload one.", i+1))
			return false
		}
	}
	errs := make([]error, len(roll.Photos))
	var wg sync.WaitGroup
	for i := range roll.Photos {
		if uploads[i] != nil {
			roll.Photos[i].Image = uploads[i]
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			roll.Photos[i].Image, errs[i] = fetchPhotoFast(c.Request.Context(), v.photos[i])
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			detail(c, http.StatusBadGateway, fmt.Sprintf("Could not load photo %d: %v", i+1, err))
			return false
		}
	}
	return true
}

// writeMemoryRoll sends the preview PNG or the print PDF, with what was used
// in X-Memory-Roll.
func writeMemoryRoll(c *gin.Context, roll memoryroll.Roll, format, name string) {
	quality := make([]string, len(roll.Photos))
	for i, p := range roll.Photos {
		quality[i] = "sharp"
		if !memoryroll.SharpEnough(p) {
			quality[i] = "blurry"
		}
	}
	summary, _ := json.Marshal(memoryRollSummary{
		Order: name, Colour: roll.Edition.Key, ColourName: roll.Edition.Name, Lids: roll.Edition.Lids,
		Tab: roll.Edition.Tab, Name1: roll.Name1, Name2: roll.Name2, Photos: len(roll.Photos),
		StripMM: int(roll.StripLength()), Pieces: roll.Pieces(), PhotoQuality: quality,
	})
	var out []byte
	var err error
	contentType := "image/png"
	if format == "pdf" {
		out, err = roll.PDF()
		contentType = "application/pdf"
	} else {
		out, err = roll.PNG()
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not build the Memory Roll print file.")
		return
	}
	c.Header("X-Memory-Roll", string(summary))
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`,
		fmt.Sprintf("%s_MR.%s", safeFilePart(name), format)))
	c.Data(http.StatusOK, contentType, out)
}
