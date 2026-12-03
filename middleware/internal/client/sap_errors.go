package client

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"
)

// FriendlySAPError meringkas body error SAP (OData v2/v4 JSON, SOAP/XML, atau halaman HTML gateway)
// menjadi kalimat yang bisa dibaca user. Body lengkap tetap disimpan terpisah (sap_response).
func FriendlySAPError(status int, body string) string {
	body = strings.TrimSpace(body)
	if msg := odataErrorMessage(body); msg != "" {
		return msg
	}
	if msg := xmlErrorMessage(body); msg != "" {
		return msg
	}
	if hint := statusHint(status); hint != "" {
		return hint
	}
	if looksLikeHTML(body) {
		return fmt.Sprintf("SAP mengembalikan halaman error (HTTP %d)", status)
	}
	return truncate(collapseSpaces(body), 300)
}

// genericODataDetails adalah pesan detail SAP yang tidak menambah informasi bagi user.
var genericODataDetails = []string{
	"the data services request could not be understood",
	"request cannot be processed because a request it depends on has failed",
	"an exception was raised",
}

func isGenericDetail(msg string) bool {
	l := strings.ToLower(msg)
	for _, g := range genericODataDetails {
		if strings.Contains(l, g) {
			return true
		}
	}
	return false
}

// odataErrorMessage membaca {"error":{"message": "..."|{"value":"..."}, "details":[...], "innererror":{"errordetails":[...]}}}.
func odataErrorMessage(body string) string {
	if !strings.HasPrefix(body, "{") {
		return ""
	}
	var env struct {
		Error map[string]json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil || env.Error == nil {
		return ""
	}
	textOf := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
		var v struct {
			Value string `json:"value"`
		}
		if json.Unmarshal(raw, &v) == nil {
			return strings.TrimSpace(v.Value)
		}
		return ""
	}
	main := textOf(env.Error["message"])
	seen := map[string]bool{strings.ToLower(main): true}
	var extra []string
	addDetails := func(raw json.RawMessage) {
		var list []map[string]json.RawMessage
		if json.Unmarshal(raw, &list) != nil {
			return
		}
		for _, d := range list {
			m := textOf(d["message"])
			if m == "" || seen[strings.ToLower(m)] || isGenericDetail(m) {
				continue
			}
			seen[strings.ToLower(m)] = true
			extra = append(extra, m)
		}
	}
	addDetails(env.Error["details"])
	var inner map[string]json.RawMessage
	if json.Unmarshal(env.Error["innererror"], &inner) == nil {
		addDetails(inner["errordetails"])
	}
	if main == "" || isGenericDetail(main) {
		if len(extra) > 0 {
			main, extra = extra[0], extra[1:]
		}
	}
	if main == "" {
		return ""
	}
	if len(extra) > 3 {
		extra = extra[:3]
	}
	if len(extra) > 0 {
		return main + " (" + strings.Join(extra, "; ") + ")"
	}
	return main
}

var xmlMsgTags = []string{"faultstring", "Note", "message", "Message", "TypeID"}

// xmlErrorMessage mengambil <faultstring>/<message>/<Note> pertama dari body SOAP/XML.
func xmlErrorMessage(body string) string {
	if !strings.HasPrefix(body, "<?xml") && !strings.HasPrefix(body, "<soap") && !strings.HasPrefix(body, "<env") && !strings.HasPrefix(body, "<error") {
		return ""
	}
	dec := xml.NewDecoder(strings.NewReader(body))
	want := map[string]bool{}
	for _, t := range xmlMsgTags {
		want[t] = true
	}
	var cur string
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		switch t := tok.(type) {
		case xml.StartElement:
			cur = t.Name.Local
		case xml.CharData:
			if want[cur] {
				if s := strings.TrimSpace(string(t)); s != "" {
					return truncate(s, 300)
				}
			}
		case xml.EndElement:
			cur = ""
		}
	}
}

func statusHint(status int) string {
	switch {
	case status == 401:
		return "Kredensial SAP ditolak (HTTP 401): cek user/password communication arrangement"
	case status == 403:
		return "Akses ke layanan SAP ditolak (HTTP 403): cek otorisasi communication arrangement"
	case status == 404:
		return "Endpoint SAP tidak ditemukan (HTTP 404): cek path di menu SAP Endpoint"
	case status == 408 || status == 504:
		return fmt.Sprintf("SAP tidak merespons tepat waktu (HTTP %d)", status)
	case status >= 500:
		return fmt.Sprintf("SAP sedang bermasalah (HTTP %d); coba lagi nanti", status)
	}
	return ""
}

var spaceRe = regexp.MustCompile(`\s+`)

func collapseSpaces(s string) string { return spaceRe.ReplaceAllString(s, " ") }

func looksLikeHTML(s string) bool {
	l := strings.ToLower(s)
	return strings.HasPrefix(l, "<html") || strings.HasPrefix(l, "<!doctype html")
}
