package httpapi

// Photo conversion for the browser: a phone photo the page cannot open itself
// (HEIC from an iPhone - Chrome cannot decode it) is sent here alone and comes
// back as a JPEG, upright and no larger than the page would have made it. The
// page then treats it as any other upload. One photo per request keeps each
// body under the frontend host's limit, which two full-size HEICs together
// would not be.

import (
	"bytes"
	"image"
	"image/jpeg"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"golang.org/x/image/draw"

	"github.com/Optiminastic/tensor-core/internal/auth"
)

const (
	// convertLongEdgeMax bounds the long edge a caller may ask for.
	convertLongEdgeMax = 4000
	// convertLongEdgeDefault matches the page's largest photo (the DNP frame).
	convertLongEdgeDefault = 2400
)

func (s *Server) registerPhotoConvert(r *gin.Engine) {
	g := r.Group("/product-creation")
	g.Use(s.guards.RequireUser())
	g.POST("/convert-photo", s.guards.RequirePermission(auth.ProductionRead.Key()), s.convertPhoto)
}

func (s *Server) convertPhoto(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxUploadedPhotoBytes+(1<<20))
	if err := c.Request.ParseMultipartForm(16 << 20); err != nil {
		detail(c, http.StatusUnprocessableEntity, "The photo could not be read; it may be larger than 15 MB.")
		return
	}
	header, err := c.FormFile("image")
	if err != nil {
		detail(c, http.StatusUnprocessableEntity, "Choose a photo.")
		return
	}
	img, err := decodeUpload(header)
	if err != nil {
		detail(c, http.StatusUnprocessableEntity, "The photo is not a JPEG, PNG, WebP or HEIC image.")
		return
	}
	edge := convertLongEdgeDefault
	if n, err := strconv.Atoi(c.PostForm("long_edge")); err == nil && n > 0 {
		edge = min(n, convertLongEdgeMax)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, fitLongEdge(img, edge), &jpeg.Options{Quality: 90}); err != nil {
		detail(c, http.StatusInternalServerError, "Could not convert the photo.")
		return
	}
	c.Data(http.StatusOK, "image/jpeg", buf.Bytes())
}

// fitLongEdge scales img down so its long edge is at most edge; a smaller
// image is returned as it is.
func fitLongEdge(img image.Image, edge int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	long := max(w, h)
	if long <= edge {
		return img
	}
	nw, nh := w*edge/long, h*edge/long
	dst := image.NewRGBA(image.Rect(0, 0, max(nw, 1), max(nh, 1)))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	return dst
}
