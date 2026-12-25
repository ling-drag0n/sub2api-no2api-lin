package apicompat

import "encoding/base64"

// anthropicMediaToResponsesPart keeps Anthropic image/document blocks as
// Responses content parts without fetching remote sources or interpreting
// arbitrary tool payloads.
func anthropicMediaToResponsesPart(block AnthropicContentBlock) (ResponsesContentPart, bool) {
	if block.Source == nil {
		return ResponsesContentPart{}, false
	}
	if block.Type == "image" {
		if uri := anthropicImageToDataURI(block.Source); uri != "" {
			return ResponsesContentPart{Type: "input_image", ImageURL: uri}, true
		}
		return ResponsesContentPart{}, false
	}
	if block.Type != "document" {
		return ResponsesContentPart{}, false
	}
	source := block.Source
	switch source.Type {
	case "base64":
		if source.MediaType != "" && source.Data != "" {
			return ResponsesContentPart{
				Type:     "input_file",
				FileData: "data:" + source.MediaType + ";base64," + source.Data,
			}, true
		}
	case "url":
		if source.URL != "" {
			return ResponsesContentPart{Type: "input_file", FileData: source.URL}, true
		}
	case "text", "plain_text":
		if source.Data != "" {
			return ResponsesContentPart{
				Type:     "input_file",
				FileData: "data:text/plain;base64," + base64.StdEncoding.EncodeToString([]byte(source.Data)),
			}, true
		}
	}
	return ResponsesContentPart{}, false
}
