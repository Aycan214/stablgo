package reporter

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/version"
)

// SARIF 2.1.0 subset: enough for GitHub code scanning.

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool        sarifTool         `json:"tool"`
	Results     []sarifResult     `json:"results"`
	Invocations []sarifInvocation `json:"invocations"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	Version        string      `json:"version"`
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules"`
}

type sarifText struct {
	Text     string `json:"text"`
	Markdown string `json:"markdown,omitempty"`
}

type sarifRule struct {
	ID                   string         `json:"id"`
	Name                 string         `json:"name"`
	ShortDescription     sarifText      `json:"shortDescription"`
	FullDescription      sarifText      `json:"fullDescription"`
	Help                 sarifText      `json:"help"`
	HelpURI              string         `json:"helpUri,omitempty"`
	DefaultConfiguration sarifConfig    `json:"defaultConfiguration"`
	Properties           map[string]any `json:"properties"`
}

type sarifConfig struct {
	Level string `json:"level"`
}

type sarifResult struct {
	RuleID              string            `json:"ruleId"`
	RuleIndex           int               `json:"ruleIndex"`
	Level               string            `json:"level"`
	Message             sarifText         `json:"message"`
	Locations           []sarifLocation   `json:"locations"`
	PartialFingerprints map[string]string `json:"partialFingerprints"`
	Properties          map[string]any    `json:"properties"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysical `json:"physicalLocation"`
}

type sarifPhysical struct {
	ArtifactLocation sarifArtifact `json:"artifactLocation"`
	Region           *sarifRegion  `json:"region,omitempty"`
}

type sarifArtifact struct {
	URI       string `json:"uri"`
	URIBaseID string `json:"uriBaseId,omitempty"`
}

// sarifRegion places a code finding on its line, so GitHub code scanning
// annotates the pull request at that line.
type sarifRegion struct {
	StartLine int `json:"startLine"`
}

func sarifLocationOf(f scanner.Finding) sarifLocation {
	loc := sarifLocation{PhysicalLocation: sarifPhysical{ArtifactLocation: sarifArtifact{URI: f.URL, URIBaseID: "%SRCROOT%"}}}
	if filepath.IsAbs(f.URL) {
		loc.PhysicalLocation.ArtifactLocation = sarifArtifact{URI: "file:///" + strings.TrimPrefix(f.URL, "/")}
	}
	if f.Line > 0 {
		loc.PhysicalLocation.Region = &sarifRegion{StartLine: f.Line}
	}
	return loc
}

type sarifInvocation struct {
	ExecutionSuccessful bool   `json:"executionSuccessful"`
	StartTimeUTC        string `json:"startTimeUtc"`
	EndTimeUTC          string `json:"endTimeUtc"`
}

// RenderSARIF serializes the report as SARIF 2.1.0.
func RenderSARIF(rep *scanner.Report) ([]byte, error) {
	ruleIndex := make(map[string]int)
	rules := make([]sarifRule, 0, len(rep.Rules))
	for _, r := range rep.Rules {
		if _, dup := ruleIndex[r.ID]; dup {
			continue
		}
		ruleIndex[r.ID] = len(rules)
		helpURI := ""
		if len(r.References) > 0 {
			helpURI = r.References[0]
		}
		props := map[string]any{"tags": append([]string{string(r.Category)}, r.Hazards...), "category": string(r.Category)}
		if len(r.Equivalents) > 0 {
			props["equivalents"] = r.Equivalents
		}
		// GitHub shows rules with a security-severity as security alerts; the
		// others are ordinary quality alerts.
		if r.Category == scanner.CategorySecurity {
			props["security-severity"] = r.Severity.SecurityScore()
		}
		rules = append(rules, sarifRule{
			ID:                   r.ID,
			Name:                 ruleName(r.ID),
			ShortDescription:     sarifText{Text: r.Title},
			FullDescription:      sarifText{Text: r.Description},
			Help:                 sarifText{Text: r.Remediation, Markdown: "**Fix:** " + r.Remediation},
			HelpURI:              helpURI,
			DefaultConfiguration: sarifConfig{Level: r.Severity.SARIFLevel()},
			Properties:           props,
		})
	}

	results := make([]sarifResult, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		idx, ok := ruleIndex[f.RuleID]
		if !ok {
			continue
		}
		msg := f.Title
		if f.Evidence != "" {
			msg += ". Evidence: " + f.Evidence
		}
		props := map[string]any{"severity": f.Severity.String(), "category": string(f.Category), "new": f.New, "confidence": string(f.Confidence)}
		level := f.Severity.SARIFLevel()
		if f.NeedsReview() {
			// Unverified: a note, so code scanning doesn't block on it.
			level = "note"
			msg += ". " + reviewNote
		}
		if f.Category == scanner.CategorySecurity {
			props["security-severity"] = f.Severity.SecurityScore()
		}
		results = append(results, sarifResult{
			RuleID:    f.RuleID,
			RuleIndex: idx,
			Level:     level,
			Message:   sarifText{Text: msg},
			Locations: []sarifLocation{sarifLocationOf(f)},
			PartialFingerprints: map[string]string{
				"stablgo/v1": f.Fingerprint,
			},
			Properties: props,
		})
	}

	doc := sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool: sarifTool{Driver: sarifDriver{
				Name:           "stablgo",
				Version:        version.String(),
				InformationURI: "https://github.com/Aycan214/stablgo",
				Rules:          rules,
			}},
			Results: results,
			Invocations: []sarifInvocation{{
				ExecutionSuccessful: !rep.Interrupted && len(rep.FailedChecks()) == 0,
				StartTimeUTC:        rep.StartedAt.UTC().Format(time.RFC3339),
				EndTimeUTC:          rep.FinishedAt.UTC().Format(time.RFC3339),
			}},
		}},
	}
	return encodeJSON(doc)
}

// ruleName turns "data.drop-column" into "DataDropColumn".
func ruleName(id string) string {
	var b strings.Builder
	for _, part := range strings.FieldsFunc(id, func(r rune) bool { return r == '.' || r == '-' || r == '_' }) {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}
