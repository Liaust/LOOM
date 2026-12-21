package projectplanning

type ContentComparisonStatus string

const (
	ContentChanged          ContentComparisonStatus = "changed"
	ContentEqual            ContentComparisonStatus = "equal"
	ContentUnknown          ContentComparisonStatus = "unknown"
	ContentCoverageGained   ContentComparisonStatus = "coverage_gained"
	ContentCoverageLost     ContentComparisonStatus = "coverage_lost"
	ContentNoPreviousRecord ContentComparisonStatus = "no_previous_record"
	ContentNoCurrentRecord  ContentComparisonStatus = "no_current_record"
)

// ComparisonContent describes applicable fields across two exact observations.
// Record absence applies only to the observations, regardless of inventory or
// history coverage. Changes supplies the evidence for membership and absence.
type ComparisonContent struct {
	Record  Ref
	LocalID string
	Title   ContentComparisonStatus `json:"Title,omitempty"`
	Body    ContentComparisonStatus `json:"Body,omitempty"`
}

func compareContent(ref Ref, id string, before, after comparisonProjectionRecord) *ComparisonContent {
	title, body := contentFields(ref.Kind)
	if !title && !body {
		return nil
	}
	fields := &ComparisonContent{Record: ref, LocalID: id}
	var absent ContentComparisonStatus
	switch {
	case before.ID == "":
		absent = ContentNoPreviousRecord
	case after.ID == "":
		absent = ContentNoCurrentRecord
	}
	if title {
		fields.Title = compareContentField(before.Content.TitleSHA256, after.Content.TitleSHA256, absent)
	}
	if body {
		fields.Body = compareContentField(before.Content.BodySHA256, after.Content.BodySHA256, absent)
	}
	return fields
}

func compareContentField(before, after string, absent ContentComparisonStatus) ContentComparisonStatus {
	switch {
	case absent != "":
		return absent
	case before == "" && after == "":
		return ContentUnknown
	case before == "":
		return ContentCoverageGained
	case after == "":
		return ContentCoverageLost
	case before == after:
		return ContentEqual
	default:
		return ContentChanged
	}
}
