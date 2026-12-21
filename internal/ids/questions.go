package ids

const AssignmentQuestionPrefix = "assignment_question"

func NewAssignmentQuestionID() string {
	return newTypedID(AssignmentQuestionPrefix)
}
