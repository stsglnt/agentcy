package export

import (
	"regexp"
	"strings"
)

// This file renders the curated concepts: documents that a lead wrote with write_concept.
// Their body is Markdown as written; the frontmatter carries the lead as the generator,
// the human's verifications, and the sources.

// curatedConcept renders one curated concept as <path>.md.
func (bundle *bundle) curatedConcept(concept Concept) string {
	var block frontmatter
	block.text("type", concept.Type)
	block.text("title", concept.Title)
	if concept.Description != "" {
		block.text("description", concept.Description)
	}
	block.textList("tags", concept.Tags)
	block.text("status", concept.Status)
	if concept.SupersededBy != "" {
		block.text("superseded_by", "/"+concept.SupersededBy+".md")
	}
	block.generated(Actor(concept.Author), timestamp(concept.Generated))
	verified := make([]string, len(concept.Verified))
	for index, at := range concept.Verified {
		verified[index] = timestamp(at)
	}
	block.verified(humanActor, verified)
	sources := make([]source, 0, len(concept.Sources))
	for _, conceptSource := range concept.Sources {
		sources = append(sources, bundle.conceptSource(conceptSource))
	}
	block.sources(sources)
	block.text("x-agentcy-trust", Trust(len(concept.Verified) > 0))
	if len(concept.StaleSources) > 0 {
		block.flag("x-agentcy-stale")
		block.textList("x-agentcy-stale-sources", concept.StaleSources)
	}

	body := strings.TrimRight(concept.Body, "\n") + "\n"
	return block.String() + body + bundle.missingFootnotes(concept)
}

// conceptSource returns the sources entry of one source of a curated concept. A message
// source cites the transcript like a mechanical concept does.
func (bundle *bundle) conceptSource(conceptSource ConceptSource) source {
	if conceptSource.Message == 0 {
		return source{id: conceptSource.ID, resource: fileResource(conceptSource.Resource), excerpt: conceptSource.Excerpt, commit: conceptSource.Commit}
	}
	entry := source{id: conceptSource.ID, resource: bundle.messageResource(conceptSource.Message)}
	if message, found := bundle.messages[conceptSource.Message]; found {
		entry.author = bundle.authorActor(message)
		entry.lastModified = timestamp(message.Created)
	}
	return entry
}

// fileResource returns the resource value of a file source in the bundle. A relative
// repository path becomes a repo: URI, because OKF v0.3 section 6 resolves a relative
// value from the concept's own folder inside the bundle, and repository files are not in
// the bundle. An https URL stays as it is.
func fileResource(resource string) string {
	if strings.HasPrefix(resource, "https://") {
		return resource
	}
	return "repo:" + resource
}

// missingFootnotes returns a footnote definition for each source that the body does not
// define, so every source has one, or "" when the body defines them all.
func (bundle *bundle) missingFootnotes(concept Concept) string {
	var builder strings.Builder
	for _, conceptSource := range concept.Sources {
		definition := regexp.MustCompile(`(?m)^\[\^` + regexp.QuoteMeta(conceptSource.ID) + `\]:`)
		if definition.MatchString(concept.Body) {
			continue
		}
		builder.WriteString("[^" + conceptSource.ID + "]: " + bundle.footnoteText(conceptSource) + "\n")
	}
	if builder.Len() == 0 {
		return ""
	}
	return "\n" + builder.String()
}

// footnoteText describes a source for its footnote definition.
func (bundle *bundle) footnoteText(conceptSource ConceptSource) string {
	if conceptSource.Message == 0 {
		text := inline(fileResource(conceptSource.Resource))
		if conceptSource.Commit != "" {
			text += " at commit " + conceptSource.Commit
		}
		return text
	}
	message, found := bundle.messages[conceptSource.Message]
	if !found {
		return "Message " + sourceID(conceptSource.Message)
	}
	return kindName(message.Kind) + " by " + inline(bundle.participant(message.Author).Label) + ", " + timestamp(message.Created)
}

// conceptEntries lists the curated concepts for the root index.
func (bundle *bundle) conceptEntries() string {
	var builder strings.Builder
	for _, concept := range bundle.concepts {
		description := concept.Description
		if description == "" {
			description = concept.Type + ", " + concept.Status + "."
		}
		builder.WriteString(indexEntry(inline(concept.Title), concept.Path+".md", description))
	}
	return builder.String()
}

// conceptLogText returns the log text of a lifecycle event of a curated concept without
// its final period, or "" for another event. The core writes these events as
// "Concept <path> <what happened>", authored by a lead, a co-lead or the human.
func (bundle *bundle) conceptLogText(message Message) string {
	role := bundle.participant(message.Author).Role
	if message.Kind != kindEvent || role == RoleWorker {
		return ""
	}
	rest, found := strings.CutPrefix(message.Body, "Concept ")
	if !found {
		return ""
	}
	path, happened, _ := strings.Cut(rest, " ")
	concept, known := bundle.conceptByPath[path]
	if !known || happened == "" {
		return ""
	}
	return "**Concept**: [" + inline(concept.Title) + "](" + concept.Path + ".md) " + inline(happened)
}
