package mediaworkflow

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Roles only model API parameters use (besides prompt, negative_prompt,
// image, video, audio, last_frame, duration, aspect_ratio, seed and fixed).
const (
	RoleResolution    = "resolution"
	RoleGenerateAudio = "generate_audio"
)

// ModelAPI makes a registry row run a hosted model endpoint (RunningHub's
// Standard Model API) instead of a workflow. The row names the endpoint and
// how request fields become body parameters, so another model on the same API
// is a new row, not new code.
type ModelAPI struct {
	// Endpoint is the model path after /openapi/v2/, e.g.
	// "sand-ai/magi-2/image-to-video".
	Endpoint string     `json:"endpoint"`
	Params   []APIParam `json:"params"`
	// RequiredAny names parameters of which at least one must be sent (a
	// reference model that needs a picture, a video or an audio).
	RequiredAny []string `json:"required_any,omitempty"`
}

// APIParam binds one request role to one body parameter.
//
//   - prompt / negative_prompt: the text, at most MaxLength characters
//   - image / video / audio: the Index-th media of that kind as a URL, or with
//     List every media of that kind as a URL array (at most MaxItems)
//   - last_frame: metadata.last_frame_image as a URL
//   - duration: whole seconds within Min / Max
//   - aspect_ratio: the request ratio through Enum (closest key wins)
//   - resolution: the request tier through Enum
//   - generate_audio: metadata.generate_audio
//   - seed: the request seed
//   - fixed: always Value
//
// Default is sent when the request leaves the role empty; without a default
// the parameter is left out. String sends a number (duration, seed, a numeric
// default or fixed value) as its decimal text, for endpoints whose schema
// types it as a string enum ("10", not 10 - HappyWan's duration).
type APIParam struct {
	Name      string            `json:"name"`
	Role      string            `json:"role"`
	Index     int               `json:"index,omitempty"`
	List      bool              `json:"list,omitempty"`
	Required  bool              `json:"required,omitempty"`
	Min       *float64          `json:"min,omitempty"`
	Max       *float64          `json:"max,omitempty"`
	MaxItems  int               `json:"max_items,omitempty"`
	MaxLength int               `json:"max_length,omitempty"`
	Enum      map[string]string `json:"enum,omitempty"`
	Default   any               `json:"default,omitempty"`
	Value     any               `json:"value,omitempty"`
	String    bool              `json:"string,omitempty"`
}

// APIRequest is a request reduced to model API inputs. Media hold what the
// client sent (data or http(s) URLs); BuildBody turns them into URLs the
// model can fetch.
type APIRequest struct {
	MediaRequest
	GenerateAudio *bool
}

var modelAPIRoles = map[string]bool{
	RolePrompt: true, RoleNegativePrompt: true, RoleImage: true, RoleVideo: true, RoleAudio: true,
	RoleLastFrame: true, RoleDuration: true, RoleAspectRatio: true, RoleResolution: true,
	RoleGenerateAudio: true, RoleSeed: true, RoleFixed: true,
}

// The endpoint is mirrored into the row's workflow_id column (64 characters).
var modelAPIEndpointPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$`)

func isMediaRole(role string) bool {
	return role == RoleImage || role == RoleVideo || role == RoleAudio
}

// Validate checks the description itself (not a request).
func (a *ModelAPI) Validate() error {
	if len(a.Endpoint) > 64 || !modelAPIEndpointPattern.MatchString(a.Endpoint) {
		return fmt.Errorf("api.endpoint must be a model path such as sand-ai/magi-2/text-to-video (at most 64 characters)")
	}
	if len(a.Params) == 0 {
		return fmt.Errorf("api.params needs at least one parameter")
	}
	names := map[string]bool{}
	for _, param := range a.Params {
		if strings.TrimSpace(param.Name) == "" {
			return fmt.Errorf("api parameter with role %q needs a name", param.Role)
		}
		if names[param.Name] {
			return fmt.Errorf("api parameter %s is listed twice", param.Name)
		}
		names[param.Name] = true
		if !modelAPIRoles[param.Role] {
			return fmt.Errorf("api parameter %s: unknown role %q", param.Name, param.Role)
		}
		if param.Index < 0 || param.MaxItems < 0 || param.MaxLength < 0 {
			return fmt.Errorf("api parameter %s: index, max_items and max_length cannot be negative", param.Name)
		}
		if param.String && (isMediaRole(param.Role) || param.Role == RoleLastFrame) {
			return fmt.Errorf("api parameter %s: string is for numbers (duration, seed, fixed values), not media", param.Name)
		}
		if param.List && (!isMediaRole(param.Role) || param.MaxItems == 0) {
			return fmt.Errorf("api parameter %s: list is for image, video or audio and needs max_items", param.Name)
		}
		if param.MaxLength > 0 && param.Role != RolePrompt && param.Role != RoleNegativePrompt {
			return fmt.Errorf("api parameter %s: max_length is for prompt texts", param.Name)
		}
		if param.Min != nil && param.Max != nil && *param.Min > *param.Max {
			return fmt.Errorf("api parameter %s: min is above max", param.Name)
		}
		if _, ok := numberOf(param.Default); param.Role == RoleDuration && param.Default != nil && !ok {
			return fmt.Errorf("api parameter %s: the default duration must be a number", param.Name)
		}
	}
	for _, name := range a.RequiredAny {
		if !names[name] {
			return fmt.Errorf("api.required_any names %s, which is not a parameter", name)
		}
	}
	return nil
}

// Param returns the first parameter bound to the role, or nil.
func (a *ModelAPI) Param(role string) *APIParam {
	for i := range a.Params {
		if a.Params[i].Role == role {
			return &a.Params[i]
		}
	}
	return nil
}

// DefaultSeconds is the duration parameter's default (0 when there is none).
func (a *ModelAPI) DefaultSeconds() float64 {
	if param := a.Param(RoleDuration); param != nil {
		if seconds, ok := numberOf(param.Default); ok {
			return seconds
		}
	}
	return 0
}

// SentResolution is the value sent for a requested tier ("" when the
// endpoint has no resolution parameter or nothing is sent).
func (a *ModelAPI) SentResolution(tier string) string {
	param := a.Param(RoleResolution)
	if param == nil {
		return ""
	}
	value, _ := param.requestValue(APIRequest{MediaRequest: MediaRequest{Resolution: tier}})
	text, _ := value.(string)
	return text
}

// MediaCapacity reports how many media of each kind the endpoint takes (and
// 1 for last_frame when it has one).
func (a *ModelAPI) MediaCapacity() map[string]int {
	capacity := map[string]int{}
	for _, param := range a.Params {
		switch {
		case param.Role == RoleLastFrame:
			capacity[RoleLastFrame] = 1
		case !isMediaRole(param.Role):
		case param.List:
			capacity[param.Role] = max(capacity[param.Role], param.MaxItems)
		default:
			capacity[param.Role] = max(capacity[param.Role], param.Index+1)
		}
	}
	return capacity
}

// BuildBody resolves a request into the endpoint's JSON body. The request is
// checked completely before resolve (upload) runs, so nothing is uploaded for
// a request that cannot run. resolve gets the media kind (image, video,
// audio) and one media input and returns the URL to send.
func (a *ModelAPI) BuildBody(req APIRequest, resolve func(kind, item string) (string, error)) (map[string]any, error) {
	capacity := a.MediaCapacity()
	media := map[string][]string{RoleImage: req.Images, RoleVideo: req.Videos, RoleAudio: req.Audios}
	for _, kind := range []string{RoleImage, RoleVideo, RoleAudio} {
		if len(media[kind]) > capacity[kind] {
			return nil, requestErrorf("this model accepts at most %d %s input(s), got %d", capacity[kind], kind, len(media[kind]))
		}
	}
	if strings.TrimSpace(req.LastFrame) != "" && capacity[RoleLastFrame] == 0 {
		return nil, requestErrorf("this model has no last-frame input")
	}
	body := make(map[string]any, len(a.Params))
	for _, param := range a.Params {
		value, ok := param.requestValue(req)
		if !ok {
			if param.Required {
				return nil, requestErrorf("%s is required by this model (%s)", param.Role, param.Name)
			}
			continue
		}
		if param.String {
			value = numberAsText(value)
		}
		if text, isText := value.(string); isText && param.MaxLength > 0 && utf8.RuneCountInString(text) > param.MaxLength {
			return nil, requestErrorf("%s is longer than %d characters", param.Role, param.MaxLength)
		}
		body[param.Name] = value
	}
	if len(a.RequiredAny) > 0 {
		found := false
		for _, name := range a.RequiredAny {
			_, sent := body[name]
			found = found || sent
		}
		if !found {
			return nil, requestErrorf("this model needs at least one of: %s", strings.Join(a.RequiredAny, ", "))
		}
	}
	for _, param := range a.Params {
		kind := param.Role
		if kind == RoleLastFrame {
			kind = KindImage
		}
		if !isMediaRole(kind) {
			continue
		}
		switch items := body[param.Name].(type) {
		case string:
			url, err := resolve(kind, items)
			if err != nil {
				return nil, err
			}
			body[param.Name] = url
		case []string:
			urls := make([]string, 0, len(items))
			for _, item := range items {
				url, err := resolve(kind, item)
				if err != nil {
					return nil, err
				}
				urls = append(urls, url)
			}
			body[param.Name] = urls
		}
	}
	return body, nil
}

// numberAsText writes a number as its shortest decimal text (10 -> "10",
// 2.5 -> "2.5"); text and other values stay as they are.
func numberAsText(value any) any {
	switch value.(type) {
	case float64, int, int64:
		if number, ok := numberOf(value); ok {
			return strconv.FormatFloat(number, 'f', -1, 64)
		}
	}
	return value
}

// requestValue is what the request gives the parameter, else its Default.
func (p APIParam) requestValue(req APIRequest) (any, bool) {
	switch p.Role {
	case RoleFixed:
		return p.Value, p.Value != nil
	case RolePrompt, RoleNegativePrompt:
		text := req.Prompt
		if p.Role == RoleNegativePrompt {
			text = req.NegativePrompt
		}
		if strings.TrimSpace(text) != "" {
			return text, true
		}
	case RoleImage, RoleVideo, RoleAudio:
		items := map[string][]string{RoleImage: req.Images, RoleVideo: req.Videos, RoleAudio: req.Audios}[p.Role]
		if p.List && len(items) > 0 {
			return append([]string(nil), items...), true
		}
		if !p.List && p.Index < len(items) {
			return items[p.Index], true
		}
	case RoleLastFrame:
		if frame := strings.TrimSpace(req.LastFrame); frame != "" {
			return frame, true
		}
	case RoleDuration:
		if req.Duration > 0 {
			return int64(math.Round(clamp(float64(req.Duration), p.Min, p.Max))), true
		}
	case RoleAspectRatio:
		if value, ok := aspectRatioValue(InputBinding{Enum: p.Enum}, req.MediaRequest); ok {
			return value, true
		}
	case RoleResolution:
		tier := strings.ToLower(strings.TrimSpace(req.Resolution))
		if tier != "" && len(p.Enum) == 0 {
			return tier, true
		}
		for key, value := range p.Enum {
			if tier != "" && strings.EqualFold(strings.TrimSpace(key), tier) {
				return value, true
			}
		}
	case RoleGenerateAudio:
		if req.GenerateAudio != nil {
			return *req.GenerateAudio, true
		}
	case RoleSeed:
		if req.Seed > 0 {
			return req.Seed, true
		}
	}
	return p.Default, p.Default != nil
}
