package api

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"main/opencode"
)

// getMedia serves an image or video a transcript refers to (an `image` or
// `video` part's url —
// see opencode/media.go): an attachment kept inline on its message, an
// opencode media blob, or a file opencode saved on this machine (what its
// image_generate tool writes). Only ids a translated transcript registered
// resolve, so this never reads an arbitrary path.
func getMedia(oc *opencode.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		src, ok := opencode.LookupMedia(c.Param("id"))
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "unknown media (reload the chat)"})
			return
		}
		// An id names one fixed source, so its bytes never change.
		c.Header("Cache-Control", "private, max-age=31536000, immutable")
		switch {
		case src.Data != "":
			b, err := base64.StdEncoding.DecodeString(src.Data)
			if err != nil {
				c.JSON(http.StatusBadGateway, gin.H{"error": "stored image is not valid base64"})
				return
			}
			c.Data(http.StatusOK, src.Mime, b)
		case src.Hash != "":
			proxyMedia(c, oc, "/api/experimental/media/"+src.Hash, src.Mime)
		case src.Path != "":
			f, err := os.Open(src.Path)
			if err == nil {
				defer f.Close()
				if st, err := f.Stat(); err == nil && !st.IsDir() {
					// Whatever named this path (a tool's result included), only
					// ever hand out images and videos. ServeContent answers
					// Range requests, which is how players seek and stream.
					head := make([]byte, 512)
					n, _ := io.ReadFull(f, head)
					if _, ok := opencode.ShowableMime(head[:n], src.Path); !ok {
						c.JSON(http.StatusForbidden, gin.H{"error": "not an image or video"})
						return
					}
					if _, err := f.Seek(0, io.SeekStart); err != nil {
						c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
						return
					}
					c.Header("Content-Type", src.Mime)
					http.ServeContent(c.Writer, c.Request, filepath.Base(src.Path), st.ModTime(), f)
					return
				}
			}
			// Not readable from here (opencode on another box, or another
			// user's file): ask opencode for it, from the file's directory.
			q := "location%5Bdirectory%5D=" + url.QueryEscape(filepath.Dir(src.Path))
			proxyMedia(c, oc, "/api/fs/read/"+url.PathEscape(filepath.Base(src.Path))+"?"+q, src.Mime)
		default:
			c.JSON(http.StatusNotFound, gin.H{"error": "empty media source"})
		}
	}
}

func proxyMedia(c *gin.Context, oc *opencode.Client, path, mime string) {
	resp, err := oc.Get(c.Request.Context(), path)
	if err != nil {
		status := http.StatusBadGateway
		var ae *opencode.APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	defer resp.Body.Close()
	ct := resp.Header.Get("Content-Type")
	if ct == "" || strings.HasPrefix(ct, "application/octet-stream") {
		ct = mime
	}
	c.Header("Content-Type", ct)
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		c.Header("Last-Modified", lm)
	} else {
		c.Header("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	}
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, resp.Body)
}
