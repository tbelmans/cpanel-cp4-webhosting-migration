package cp4

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCronFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jobs/history/appcomponent/79611":
			_, _ = w.Write([]byte(`[{"id":17949761,"status":40,"msg":"Insert cron"},{"id":17949739,"status":50,"msg":"Insert URL"}]`))
		case "/jobs/history/root/17949761":
			_, _ = w.Write([]byte(`{"id":17949761,"status":40,"msg":"Insert cron","excTrace":[],"logs":[],"jobs":[
				{"id":17949766,"status":40,"msg":"Update Cron for Systemgroup","jobs":[
					{"id":17949767,"status":40,"msg":"Update Cron on Appcomponent's System","eClass":"Level27\\AppBundle\\Entity\\Cron","eId":2620,"system":4487,"excCode":500,
					 "excMsg":"chef_client_failed with exception: cron_agency[vd36412] had an error: ArgumentError: Unkown app_type cosmos","jobs":[]},
					{"id":17949768,"status":40,"msg":"other cron","eClass":"Level27\\AppBundle\\Entity\\Cron","eId":9999,"excMsg":"not ours","jobs":[]}]}]}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	got, err := New(srv.URL, "tok").CronFailure(context.Background(), 79611, 2620)
	if err != nil {
		t.Fatal(err)
	}
	want := "Update Cron on Appcomponent's System (system 4487), code 500: chef_client_failed with exception: cron_agency[vd36412] had an error: ArgumentError: Unkown app_type cosmos"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if strings.Contains(got, "not ours") {
		t.Fatal("another cron's error included")
	}
}

func TestCreateCronPayload(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apps/22896/components/79716/crons" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		bodies = append(bodies, m)
		_, _ = w.Write([]byte(`{"cron":{"id":2625,"name":"x","command":"c","schedule":"s","status":"creating"}}`))
	}))
	defer srv.Close()
	cl := New(srv.URL, "tok")

	cr, err := cl.CreateCron(context.Background(), 22896, 79716, 4487, "exportauto", "php /var/web/vd36432/scripts/exportautoscout24.php", "23 18 * * *")
	if err != nil || cr.ID != 2625 || cr.Status != "creating" {
		t.Fatalf("got %+v, %v", cr, err)
	}
	want := map[string]any{"name": "exportauto", "command": "php /var/web/vd36432/scripts/exportautoscout24.php", "schedule": "23 18 * * *", "selectedSystem": float64(4487)}
	if len(bodies[0]) != len(want) {
		t.Fatalf("payload %v", bodies[0])
	}
	for k, v := range want {
		if bodies[0][k] != v {
			t.Errorf("%s = %v, want %v", k, bodies[0][k], v)
		}
	}
	// Without a known server the field is left out.
	if _, err := cl.CreateCron(context.Background(), 22896, 79716, 0, "n", "c", "s"); err != nil {
		t.Fatal(err)
	}
	if _, has := bodies[1]["selectedSystem"]; has {
		t.Errorf("selectedSystem sent without a system: %v", bodies[1])
	}
}
