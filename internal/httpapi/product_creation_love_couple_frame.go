package httpapi

import (
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/lovecoupleframe"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// The store's names for the Love Couple Frame's inputs (Globo options), as
// normalisePropKey reads them: "phrase", "first-name", "second-name" and
// "photo-1" to "photo-4".
const (
	lcfSKU       = "LCF"
	lcfKeyPhrase = "phrase"
	lcfKeyName1  = "first name"
	lcfKeyName2  = "second name"
)

// lcfPhotoKey is the key of photo n (1 to 4).
func lcfPhotoKey(n int) string { return fmt.Sprintf("photo %d", n) }

// loveCoupleFrameRequest is the JSON form: an order, and anything the
// operator changed on it.
type loveCoupleFrameRequest struct {
	OrderNumber string          `json:"order_number"`
	Format      string          `json:"format"`
	Phrase      string          `json:"phrase"`
	Name1       string          `json:"name_1"`
	Name2       string          `json:"name_2"`
	Photos      [4]*photoAdjust `json:"photos"`
}

// loveCoupleFrameSummary is what was used, sent back in X-Love-Couple-Frame
// so the page can show it next to the preview.
type loveCoupleFrameSummary struct {
	Order          string   `json:"order"`
	Phrase         int      `json:"phrase"`
	PhraseTitle    string   `json:"phrase_title"`
	PhraseSubtitle string   `json:"phrase_subtitle"`
	Name1          string   `json:"name_1"`
	Name2          string   `json:"name_2"`
	NamesLine      string   `json:"names_line"`
	NamesSmall     bool     `json:"names_small"`
	PhotoQuality   []string `json:"photo_quality"`
}

// lcfOrderValues are the inputs one order carries.
type lcfOrderValues struct {
	phrase, name1, name2 string
	photos               [4]string
}

// loveCoupleFrame builds a Love Couple Frame's photo page: from an order's
// phrase, names and four photos (JSON), or from values and photos the
// operator gives (multipart).
func (s *Server) loveCoupleFrame(c *gin.Context) {
	if strings.HasPrefix(c.ContentType(), "multipart/") {
		s.loveCoupleFrameUploaded(c)
		return
	}
	var req loveCoupleFrameRequest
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
	values, problem := lcfValues(order)
	if problem != "" {
		detail(c, http.StatusUnprocessableEntity, problem)
		return
	}
	frame, ok := loveCoupleFrameChoices(c, values, req.Phrase, req.Name1, req.Name2)
	if !ok {
		return
	}
	if !fetchLoveCoupleFramePhotos(c, values, &frame, [4]image.Image{}) {
		return
	}
	for i, a := range req.Photos {
		applyAdjust(&frame.Photos[i], a)
	}
	writeLoveCoupleFrame(c, frame, format, order.OrderNumber)
}

// loveCoupleFrameUploaded is the manual form. With from_order=true the order
// is read and only what was sent replaces its values (new photos from the
// customer); otherwise nothing is read and the order number, if any, only
// labels the page.
func (s *Server) loveCoupleFrameUploaded(c *gin.Context) {
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4*maxUploadedPhotoBytes+(1<<20))
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		detail(c, http.StatusUnprocessableEntity, "The uploaded photos could not be read; send smaller photos.")
		return
	}
	format, ok := secretFrameFormat(c, c.PostForm("format"))
	if !ok {
		return
	}
	var values lcfOrderValues
	name := "CUSTOM"
	if n := strings.TrimSpace(c.PostForm("order_number")); n != "" && c.PostForm("from_order") == "true" {
		order, ok := s.secretFrameOrder(c, n)
		if !ok {
			return
		}
		v, problem := lcfValues(order)
		if problem != "" {
			detail(c, http.StatusUnprocessableEntity, problem)
			return
		}
		values, name = v, order.OrderNumber
	} else if n != "" {
		name = n
	}
	frame, ok := loveCoupleFrameChoices(c, values, c.PostForm("phrase"), c.PostForm("name_1"), c.PostForm("name_2"))
	if !ok {
		return
	}
	var uploads [4]image.Image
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
	if !fetchLoveCoupleFramePhotos(c, values, &frame, uploads) {
		return
	}
	for i := range frame.Photos {
		applyAdjust(&frame.Photos[i], formAdjust(c, fmt.Sprintf("photo%d", i+1)))
	}
	writeLoveCoupleFrame(c, frame, format, name)
}

// lcfValues reads the Love Couple Frame line of an order: the line whose SKU
// is LCF, or failing that the one carrying a phrase and photo 1.
func lcfValues(order gen.Order) (lcfOrderValues, string) {
	var lines []production.LineItem
	if err := json.Unmarshal(order.LineItems, &lines); err != nil {
		return lcfOrderValues{}, "This order's line items could not be read."
	}
	var fallback *lcfOrderValues
	for _, li := range lines {
		v := lcfOrderValues{}
		for _, p := range li.Properties {
			value := strings.TrimSpace(p.Value)
			switch key := normalisePropKey(p.Name); key {
			case lcfKeyPhrase:
				v.phrase = value
			case lcfKeyName1:
				v.name1 = value
			case lcfKeyName2:
				v.name2 = value
			default:
				for n := 1; n <= 4; n++ {
					if key == lcfPhotoKey(n) {
						v.photos[n-1] = value
					}
				}
			}
		}
		if li.SKU != nil && isLCFSKU(*li.SKU) {
			return v, ""
		}
		if fallback == nil && v.phrase != "" && v.photos[0] != "" {
			fallback = &v
		}
	}
	if fallback != nil {
		return *fallback, ""
	}
	return lcfOrderValues{}, fmt.Sprintf("Order %s has no Love Couple Frame.", order.OrderNumber)
}

func isLCFSKU(sku string) bool {
	sku = strings.ToUpper(strings.TrimSpace(sku))
	return sku == lcfSKU || strings.HasPrefix(sku, lcfSKU+"-")
}

// loveCoupleFrameChoices settles the phrase and both names: the operator's
// value when given, else the order's.
func loveCoupleFrameChoices(c *gin.Context, v lcfOrderValues, phrase, name1, name2 string) (lovecoupleframe.Frame, bool) {
	var frame lovecoupleframe.Frame
	given := strings.TrimSpace(firstNonEmpty(phrase, v.phrase))
	if given == "" {
		detail(c, http.StatusUnprocessableEntity, "Choose the phrase: none was given, and the order has none.")
		return frame, false
	}
	p, ok := lovecoupleframe.FindPhrase(given)
	if !ok {
		detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("Phrase %q is not one of the 5 Love Couple Frame phrases.", given))
		return frame, false
	}
	frame.Phrase = p
	frame.Name1 = strings.TrimSpace(firstNonEmpty(name1, v.name1))
	frame.Name2 = strings.TrimSpace(firstNonEmpty(name2, v.name2))
	if frame.Name1 == "" || frame.Name2 == "" {
		detail(c, http.StatusUnprocessableEntity, "Enter both names: the frame prints them as Name 1 & Name 2.")
		return frame, false
	}
	return frame, true
}

// fetchLoveCoupleFramePhotos fills all four photos: an upload when given,
// else the order's link, the downloads at once.
func fetchLoveCoupleFramePhotos(c *gin.Context, v lcfOrderValues, frame *lovecoupleframe.Frame, uploads [4]image.Image) bool {
	for i := range uploads {
		if uploads[i] == nil && v.photos[i] == "" {
			detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("There is no photo %d: upload one.", i+1))
			return false
		}
	}
	var errs [4]error
	var wg sync.WaitGroup
	for i := range uploads {
		if uploads[i] != nil {
			frame.Photos[i].Image = uploads[i]
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			frame.Photos[i].Image, errs[i] = fetchPhotoFast(c.Request.Context(), v.photos[i])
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

// writeLoveCoupleFrame sends the preview PNG or the print PDF, with what was
// used in X-Love-Couple-Frame.
func writeLoveCoupleFrame(c *gin.Context, frame lovecoupleframe.Frame, format, name string) {
	size, err := frame.NameSizeMM()
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not build the Love Couple Frame page.")
		return
	}
	quality := frame.PhotoQuality()
	q := make([]string, len(quality))
	for i, v := range quality {
		q[i] = string(v)
	}
	summary, _ := json.Marshal(loveCoupleFrameSummary{
		Order: name, Phrase: frame.Phrase.Number, PhraseTitle: frame.Phrase.Title,
		PhraseSubtitle: frame.Phrase.Subtitle, Name1: frame.Name1, Name2: frame.Name2,
		NamesLine: frame.NamesLine(), NamesSmall: size < lovecoupleframe.SmallNamesMM, PhotoQuality: q,
	})
	var out []byte
	contentType := "image/png"
	if format == "pdf" {
		out, err = frame.PDF(name)
		contentType = "application/pdf"
	} else {
		out, err = frame.PNG()
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not build the Love Couple Frame page.")
		return
	}
	c.Header("X-Love-Couple-Frame", string(summary))
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`,
		fmt.Sprintf("%s_LCF.%s", safeFilePart(name), format)))
	c.Data(http.StatusOK, contentType, out)
}
