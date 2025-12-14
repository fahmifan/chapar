package importer

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/chapar-rest/chapar/internal/domain"
	"github.com/chapar-rest/chapar/internal/repository"
	"github.com/google/uuid"
)

// curlCommand represents a parsed curl command
type curlCommand struct {
	url         string
	method      string
	headers     map[string]string
	body        string
	bodyType    string
	formData    []domain.FormField
	urlEncoded  []domain.KeyValue
	queryParams []domain.KeyValue
	user        string // for basic auth (username:password)
	userAgent   string
	referer     string
	cookie      string
	compressed  bool
}

// token represents a lexical token from the curl command
type token struct {
	value string
	kind  string // "flag", "value", "text"
}

// flagAliases maps short flags to their long form equivalents
var flagAliases = map[string]string{
	"-X": "--request",
	"-H": "--header",
	"-d": "--data",
	"-F": "--form",
	"-u": "--user",
	"-A": "--user-agent",
	"-b": "--cookie",
	"-e": "--referer",
	"-I": "--head",
}

// booleanFlags are flags that don't require a value
var booleanFlags = map[string]bool{
	"--compressed":            true,
	"--head":                  true,
	"--insecure":              true,
	"--location":              true,
	"--silent":                true,
	"--verbose":               true,
	"--include":               true,
	"--fail":                  true,
	"--show-error":            true,
	"--globoff":               true,
	"--no-keepalive":          true,
	"--no-sessionid":          true,
	"--get":                   true,
	"--http1.0":               true,
	"--http1.1":               true,
	"--http2":                 true,
	"--http2-prior-knowledge": true,
	"--http3":                 true,
	"-k":                      true,
	"-L":                      true,
	"-s":                      true,
	"-v":                      true,
	"-i":                      true,
	"-f":                      true,
	"-S":                      true,
	"-g":                      true,
	"-I":                      true,
	"-G":                      true,
}

// tokenize breaks a curl command into tokens
func tokenize(input string) ([]token, error) {
	var tokens []token
	runes := []rune(input)
	i := 0

	for i < len(runes) {
		// Skip whitespace
		if runes[i] == ' ' || runes[i] == '\t' || runes[i] == '\n' || runes[i] == '\r' {
			i++
			continue
		}

		// Handle quoted strings
		if runes[i] == '"' || runes[i] == '\'' {
			quote := runes[i]
			i++ // skip opening quote
			start := i
			escaped := false
			var buf strings.Builder

			for i < len(runes) {
				if escaped {
					// Handle escape sequences
					switch runes[i] {
					case 'n':
						buf.WriteRune('\n')
					case 't':
						buf.WriteRune('\t')
					case 'r':
						buf.WriteRune('\r')
					case '\\':
						buf.WriteRune('\\')
					case '"':
						buf.WriteRune('"')
					case '\'':
						buf.WriteRune('\'')
					default:
						buf.WriteRune(runes[i])
					}
					escaped = false
					i++
					continue
				}

				if runes[i] == '\\' {
					escaped = true
					i++
					continue
				}

				if runes[i] == quote {
					break
				}

				buf.WriteRune(runes[i])
				i++
			}

			if i >= len(runes) {
				return nil, fmt.Errorf("unclosed quote at position %d", start)
			}

			tokens = append(tokens, token{value: buf.String(), kind: "value"})
			i++ // skip closing quote
			continue
		}

		// Handle flags and regular text
		start := i
		for i < len(runes) && runes[i] != ' ' && runes[i] != '\t' && runes[i] != '\n' && runes[i] != '\r' {
			i++
		}

		value := string(runes[start:i])
		if strings.HasPrefix(value, "-") {
			// Check for --flag=value format
			if strings.Contains(value, "=") {
				parts := strings.SplitN(value, "=", 2)
				tokens = append(tokens, token{value: parts[0], kind: "flag"})
				tokens = append(tokens, token{value: parts[1], kind: "value"})
			} else {
				tokens = append(tokens, token{value: value, kind: "flag"})
			}
		} else {
			tokens = append(tokens, token{value: value, kind: "text"})
		}
	}

	return tokens, nil
}

// parseCurlCommand parses a tokenized curl command into a curlCommand struct
func parseCurlCommand(tokens []token) (*curlCommand, error) {
	cmd := &curlCommand{
		headers:  make(map[string]string),
		method:   "GET",
		bodyType: domain.RequestBodyTypeNone,
	}

	var dataFlags []string // collect all data for combination
	var formFlags []string // collect all form data

	i := 0
	// Skip "curl" if it's the first token
	if i < len(tokens) && tokens[i].value == "curl" {
		i++
	}

	for i < len(tokens) {
		tok := tokens[i]

		// Normalize flag using aliases
		flag := tok.value
		if alias, ok := flagAliases[flag]; ok {
			flag = alias
		}

		switch flag {
		case "--request", "-X":
			if i+1 < len(tokens) {
				cmd.method = strings.ToUpper(tokens[i+1].value)
				i += 2
			} else {
				return nil, fmt.Errorf("--request requires a value")
			}

		case "--header", "-H":
			if i+1 < len(tokens) {
				header := tokens[i+1].value
				parts := strings.SplitN(header, ":", 2)
				if len(parts) == 2 {
					key := strings.TrimSpace(parts[0])
					value := strings.TrimSpace(parts[1])
					cmd.headers[key] = value
				}
				i += 2
			} else {
				return nil, fmt.Errorf("--header requires a value")
			}

		case "--data", "--data-raw", "--data-binary", "-d":
			if i+1 < len(tokens) {
				dataFlags = append(dataFlags, tokens[i+1].value)
				if cmd.method == "GET" {
					cmd.method = "POST"
				}
				i += 2
			} else {
				return nil, fmt.Errorf("%s requires a value", flag)
			}

		case "--form", "-F":
			if i+1 < len(tokens) {
				formFlags = append(formFlags, tokens[i+1].value)
				if cmd.method == "GET" {
					cmd.method = "POST"
				}
				i += 2
			} else {
				return nil, fmt.Errorf("--form requires a value")
			}

		case "--user", "-u":
			if i+1 < len(tokens) {
				cmd.user = tokens[i+1].value
				i += 2
			} else {
				return nil, fmt.Errorf("--user requires a value")
			}

		case "--user-agent", "-A":
			if i+1 < len(tokens) {
				cmd.userAgent = tokens[i+1].value
				i += 2
			} else {
				return nil, fmt.Errorf("--user-agent requires a value")
			}

		case "--referer", "--referrer", "-e":
			if i+1 < len(tokens) {
				cmd.referer = tokens[i+1].value
				i += 2
			} else {
				return nil, fmt.Errorf("--referer requires a value")
			}

		case "--cookie", "-b":
			if i+1 < len(tokens) {
				cmd.cookie = tokens[i+1].value
				i += 2
			} else {
				return nil, fmt.Errorf("--cookie requires a value")
			}

		case "--url":
			if i+1 < len(tokens) {
				cmd.url = tokens[i+1].value
				i += 2
			} else {
				return nil, fmt.Errorf("--url requires a value")
			}

		case "--head", "-I":
			cmd.method = "HEAD"
			i++

		case "--compressed":
			cmd.compressed = true
			i++

		default:
			// Check if it's a boolean flag
			if booleanFlags[flag] {
				i++
			} else if tok.kind == "flag" {
				// Unknown flag with potential value - skip both
				if i+1 < len(tokens) && tokens[i+1].kind == "value" {
					i += 2
				} else {
					i++
				}
			} else {
				// Positional argument - likely the URL
				if cmd.url == "" {
					cmd.url = tok.value
				}
				i++
			}
		}
	}

	// Process data flags
	if len(dataFlags) > 0 {
		cmd.body = strings.Join(dataFlags, "&")
		cmd.bodyType = detectBodyType(cmd.body, cmd.headers)
	}

	// Process form flags
	if len(formFlags) > 0 {
		parseFormData(formFlags, cmd)
	}

	// Extract query parameters from URL
	if cmd.url != "" {
		if err := extractQueryParams(cmd); err != nil {
			return nil, err
		}
	}

	return cmd, nil
}

// detectBodyType attempts to determine the body type from content and headers
func detectBodyType(body string, headers map[string]string) string {
	// Check Content-Type header first
	for key, value := range headers {
		if strings.EqualFold(key, "content-type") {
			lowerVal := strings.ToLower(value)
			if strings.Contains(lowerVal, "application/json") {
				return domain.RequestBodyTypeJSON
			}
			if strings.Contains(lowerVal, "application/xml") || strings.Contains(lowerVal, "text/xml") {
				return domain.RequestBodyTypeXML
			}
			if strings.Contains(lowerVal, "application/x-www-form-urlencoded") {
				return domain.RequestBodyTypeUrlencoded
			}
			if strings.Contains(lowerVal, "text/") {
				return domain.RequestBodyTypeText
			}
		}
	}

	// Try to detect JSON
	trimmed := strings.TrimSpace(body)
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
		// Validate it's actual JSON
		var js json.RawMessage
		if json.Unmarshal([]byte(body), &js) == nil {
			return domain.RequestBodyTypeJSON
		}
	}

	// Try to detect XML
	if strings.HasPrefix(trimmed, "<") && strings.HasSuffix(trimmed, ">") {
		return domain.RequestBodyTypeXML
	}

	// Check if it looks like URL-encoded data
	if strings.Contains(body, "=") && !strings.Contains(body, " ") {
		return domain.RequestBodyTypeUrlencoded
	}

	return domain.RequestBodyTypeText
}

// parseFormData processes form data flags into FormField or URLEncoded format
func parseFormData(formFlags []string, cmd *curlCommand) {
	hasFiles := false

	for _, formValue := range formFlags {
		parts := strings.SplitN(formValue, "=", 2)
		if len(parts) != 2 {
			continue
		}

		key := parts[0]
		value := parts[1]

		// Check if it's a file upload (starts with @)
		if strings.HasPrefix(value, "@") {
			hasFiles = true
			filePath := strings.TrimPrefix(value, "@")
			cmd.formData = append(cmd.formData, domain.FormField{
				ID:     uuid.New().String(),
				Type:   "file",
				Key:    key,
				Files:  []string{filePath},
				Enable: true,
			})
		} else {
			cmd.formData = append(cmd.formData, domain.FormField{
				ID:     uuid.New().String(),
				Type:   "text",
				Key:    key,
				Value:  value,
				Enable: true,
			})
		}
	}

	if hasFiles {
		cmd.bodyType = domain.RequestBodyTypeFormData
	} else {
		// Convert to URL-encoded if no files
		cmd.bodyType = domain.RequestBodyTypeUrlencoded
		for _, field := range cmd.formData {
			cmd.urlEncoded = append(cmd.urlEncoded, domain.KeyValue{
				Key:   field.Key,
				Value: field.Value,
			})
		}
		cmd.formData = nil
	}
}

// extractQueryParams extracts query parameters from the URL
func extractQueryParams(cmd *curlCommand) error {
	parsedURL, err := url.Parse(cmd.url)
	if err != nil {
		return err
	}

	queryParams := parsedURL.Query()
	for key, values := range queryParams {
		for _, value := range values {
			cmd.queryParams = append(cmd.queryParams, domain.KeyValue{
				Key:   key,
				Value: value,
			})
		}
	}

	// Clean URL (remove query string)
	parsedURL.RawQuery = ""
	cmd.url = parsedURL.String()

	return nil
}

// ImportCurlCommand imports a curl command and creates a request in the default collection
func ImportCurlCommand(curlCommand string, repo repository.RepositoryV2) error {
	// Tokenize the curl command
	tokens, err := tokenize(curlCommand)
	if err != nil {
		return fmt.Errorf("failed to tokenize curl command: %w", err)
	}

	// Parse tokens into structured command
	cmd, err := parseCurlCommand(tokens)
	if err != nil {
		return fmt.Errorf("failed to parse curl command: %w", err)
	}

	// Validate we have a URL
	if cmd.url == "" {
		return fmt.Errorf("no URL found in curl command")
	}

	// Generate name from URL
	name := generateRequestName(cmd.url)

	// Create request
	chaparRequest := &domain.Request{
		MetaData: domain.RequestMeta{
			ID:   uuid.New().String(),
			Name: name,
			Type: domain.RequestTypeHTTP,
		},
		Kind: domain.KindRequest,
		Spec: domain.RequestSpec{
			HTTP: &domain.HTTPRequestSpec{
				Method: cmd.method,
				URL:    cmd.url,
				Request: &domain.HTTPRequest{
					Headers:     convertHeaders(cmd),
					QueryParams: cmd.queryParams,
					Body:        createBody(cmd),
					Auth:        createAuth(cmd),
				},
			},
		},
	}

	// Save request
	if err := repo.CreateRequest(chaparRequest, nil); err != nil {
		return err
	}

	return nil
}

// generateRequestName creates a meaningful name from the URL
func generateRequestName(urlStr string) string {
	parsedURL, err := url.Parse(urlStr)
	if err != nil {
		return "Imported Curl Request"
	}

	// Use the last path segment if available
	path := strings.Trim(parsedURL.Path, "/")
	if path != "" {
		parts := strings.Split(path, "/")
		if len(parts) > 0 {
			return parts[len(parts)-1]
		}
	}

	// Use hostname if no path
	if parsedURL.Host != "" {
		return parsedURL.Host
	}

	return "Imported Curl Request"
}

// convertHeaders converts parsed headers to domain.KeyValue format
func convertHeaders(cmd *curlCommand) []domain.KeyValue {
	var headers []domain.KeyValue

	// Add parsed headers
	for key, value := range cmd.headers {
		headers = append(headers, domain.KeyValue{
			Key:    key,
			Value:  value,
			Enable: true,
		})
	}

	// Add User-Agent if specified
	if cmd.userAgent != "" {
		headers = append(headers, domain.KeyValue{
			Key:    "User-Agent",
			Value:  cmd.userAgent,
			Enable: true,
		})
	}

	// Add Referer if specified
	if cmd.referer != "" {
		headers = append(headers, domain.KeyValue{
			Key:    "Referer",
			Value:  cmd.referer,
			Enable: true,
		})
	}

	// Add Cookie if specified
	if cmd.cookie != "" {
		headers = append(headers, domain.KeyValue{
			Key:    "Cookie",
			Value:  cmd.cookie,
			Enable: true,
		})
	}

	// Add Accept-Encoding if compressed
	if cmd.compressed {
		headers = append(headers, domain.KeyValue{
			Key:    "Accept-Encoding",
			Value:  "gzip, deflate, br",
			Enable: true,
		})
	}

	return headers
}

// createBody creates the appropriate Body structure based on parsed data
func createBody(cmd *curlCommand) domain.Body {
	body := domain.Body{
		Type: cmd.bodyType,
	}

	switch cmd.bodyType {
	case domain.RequestBodyTypeJSON, domain.RequestBodyTypeXML, domain.RequestBodyTypeText:
		body.Data = cmd.body

	case domain.RequestBodyTypeFormData:
		body.FormData = domain.FormData{
			Fields: cmd.formData,
		}

	case domain.RequestBodyTypeUrlencoded:
		body.URLEncoded = cmd.urlEncoded
	}

	return body
}

// createAuth creates the Auth structure if authentication is specified
func createAuth(cmd *curlCommand) domain.Auth {
	auth := domain.Auth{
		Type: domain.AuthTypeNone,
	}

	// Parse basic auth from --user flag
	if cmd.user != "" {
		parts := strings.SplitN(cmd.user, ":", 2)
		username := parts[0]
		password := ""
		if len(parts) == 2 {
			password = parts[1]
		}

		auth.Type = domain.AuthTypeBasic
		auth.BasicAuth = &domain.BasicAuth{
			Username: username,
			Password: password,
		}
	}

	return auth
}

func debugJSON(msg string, data any) error {
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}

	fmt.Println(msg, string(out))
	return nil
}
