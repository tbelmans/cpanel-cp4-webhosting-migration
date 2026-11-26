package cp4

import "testing"

func TestRecordBodyPriority(t *testing.T) {
	mx := recordBody(Record{Type: "MX", Name: "", Content: "mail.example.be.", Priority: 0})
	if p, ok := mx["priority"]; !ok || p != 0 {
		t.Fatalf("MX with priority 0: priority = %v, present %v; want 0, sent", p, ok)
	}
	if p := recordBody(Record{Type: "MX", Content: "mail.example.be.", Priority: 10})["priority"]; p != 10 {
		t.Fatalf("MX priority = %v, want 10", p)
	}
	if _, ok := recordBody(Record{Type: "A", Name: "mail", Content: "192.0.2.1"})["priority"]; ok {
		t.Fatal("an A record must not carry a priority")
	}
}

func TestRootTaskFailure(t *testing.T) {
	raw := []byte(`{"rootTask":{"id":8312,"status":"error","tasks":[
		{"name":"app_creation","status":"error","templateDefinition":"{\"long\":true}","taskSteps":[{"name":"app_creation","status":"error","failMsg":{"en":"Project creation failed","nl":"Project aanmaken mislukt"}}]},
		{"name":"php_component_creation_allocation","status":"to_do","taskSteps":[{"name":"php_component_creation","status":"to_do","failMsg":{"en":"Php appcomponent creation has failed"}}]}]}}`)
	got := rootTaskFailure(raw)
	want := `step "app_creation" of task "app_creation": Project creation failed. `
	if len(got) < len(want) || got[:len(want)] != want {
		t.Fatalf("got %q", got)
	}
	if got := rootTaskFailure([]byte(`not json`)); got[:len("no failed step reported")] != "no failed step reported" {
		t.Fatalf("got %q", got)
	}
}
