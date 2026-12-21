package notesworkspace

import "testing"

func TestOwnedAcceptancePathsKeepPrivateDirectoryFences(t *testing.T) {
	for _, path := range []string{"Documents/.loom-acceptance/mobile", "Documents/.loom-acceptance/mobile/note.md"} {
		if err := validateDirectoryPath(path); err != nil {
			t.Fatalf("owned test path denied: %s: %v", path, err)
		}
	}
	for _, path := range []string{".loom/config", ".git/config", "Documents/.loom-acceptance/.secret", "Documents/.loom-acceptance/../escape", "credentials/mail", "private_no_index/note.md"} {
		if validateDirectoryPath(path) == nil {
			t.Fatalf("private or unsafe path admitted: %s", path)
		}
	}
}
