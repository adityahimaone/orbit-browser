package service

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	_ "image/png"
	"regexp"

	"github.com/adityahimaone/orbit-browser/internal/mcp"
)

// Orbit Link carries at most 1 MiB in one message.
const (
	maxImage = 600 << 10
	maxText  = 200 << 10
)

var (
	fileLink  = regexp.MustCompile(`(?m)^(- )?\[Snapshot\]\([^)\n]*\.yml\)`)
	otherLink = regexp.MustCompile(`(?m)^- (\[Screenshot[^\]]*\]\([^)\n]*\)|New console entries: .*)\n?`)
)

// shrink keeps an answer small enough to travel: long text is cut and large pictures become JPEG.
func shrink(r mcp.Result) mcp.Result {
	images := 0
	for i := range r.Content {
		c := &r.Content[i]
		// The tool program points at files inside the container. The agent can not read those.
		c.Text = fileLink.ReplaceAllString(c.Text, "${1}(not sent: call browser_snapshot to read the page)")
		c.Text = otherLink.ReplaceAllString(c.Text, "")
		if len(c.Text) > maxText {
			c.Text = c.Text[:maxText] + "\n[cut: the page is too long, ask for a part of it]"
		}
		if c.Type != "image" {
			continue
		}
		if images++; images > 1 {
			*c = mcp.Content{Type: "text", Text: "[further picture left out]"}
			continue
		}
		if len(c.Data) <= maxImage {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(c.Data)
		if err != nil {
			continue
		}
		img, _, err := image.Decode(bytes.NewReader(raw))
		if err != nil {
			*c = mcp.Content{Type: "text", Text: "[picture too large]"}
			continue
		}
		for _, q := range []int{70, 45, 25} {
			var b bytes.Buffer
			if jpeg.Encode(&b, img, &jpeg.Options{Quality: q}) != nil {
				break
			}
			c.Data, c.MimeType = base64.StdEncoding.EncodeToString(b.Bytes()), "image/jpeg"
			if len(c.Data) <= maxImage {
				break
			}
		}
		if len(c.Data) > maxImage {
			*c = mcp.Content{Type: "text", Text: "[picture too large, take one of a smaller area]"}
		}
	}
	return r
}
