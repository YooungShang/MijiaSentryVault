package main

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"time"
)

// Local redacted diagnostic for the Xiaomi passToken login flow.
// Prints hosts/paths, status codes, cookie NAMES (never values), and JSON keys.
func readEnv(path string) map[string]string {
	b, err := os.ReadFile(path)
	if err != nil { panic(err) }
	m := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "G1_") {
			if k, v, ok := strings.Cut(line, "="); ok { m[k] = strings.TrimSpace(v) }
		}
	}
	return m
}

func genDeviceID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("android_%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func hostPath(u *url.URL) string { return u.Scheme + "://" + u.Host + u.Path }

func main() {
	env := readEnv(`probe/g1/token.env`)
	userID, passToken := env["G1_USER_ID"], env["G1_PASS_TOKEN"]
	if userID == "" || passToken == "" { panic("missing G1 token env") }
	deviceID := genDeviceID()
	if d := os.Getenv("G1_DEVICE_ID"); d != "" { deviceID = d }
	fmt.Printf("userIdLen=%d passTokenLen=%d deviceIdSource=%s\n", len(userID), len(passToken), map[bool]string{true: "env", false: "generated"}[os.Getenv("G1_DEVICE_ID") != ""])

	// Step 1: serviceLogin with userId/passToken/deviceId cookies.
	u1 := "https://account.xiaomi.com/pass/serviceLogin?_json=true&sid=xiaomiio"
	req1, _ := http.NewRequest("GET", u1, nil)
	req1.Header.Set("Cookie", fmt.Sprintf("userId=%s; passToken=%s; deviceId=%s", userID, passToken, deviceID))
	client := &http.Client{Timeout: 20 * time.Second}
	res1, err := client.Do(req1)
	if err != nil { fmt.Println("step1 err:", err); return }
	body1, _ := io.ReadAll(res1.Body); res1.Body.Close()
	text := strings.TrimPrefix(string(body1), "&&&START&&&")
	var v1 map[string]any
	if err := json.Unmarshal([]byte(text), &v1); err != nil { fmt.Println("step1 json err:", err, "len=", len(body1)); return }
	fmt.Printf("step1 status=%d keys=", res1.StatusCode)
	for k := range v1 { fmt.Printf("%s ", k) }
	fmt.Println()
	for _, k := range []string{"code", "description", "result", "desc"} { if x, ok := v1[k]; ok { fmt.Printf("  %s=%v\n", k, x) } }
	if ss, ok := v1["ssecurity"].(string); ok { fmt.Printf("  ssecurityLen=%d passTokenLen=%d\n", len(ss), len(fmt.Sprint(v1["passToken"]))) }
	loc, _ := v1["location"].(string)
	if loc == "" { fmt.Println("no location; stop"); return }
	lu, err := url.Parse(loc)
	if err != nil { fmt.Println("location parse err:", err); return }
	fmt.Printf("location: %s (queryKeys=", hostPath(lu))
	for k := range lu.Query() { fmt.Printf("%s ", k) }
	fmt.Println(")")

	// Step 2: follow location with a cookie jar, tracing redirects.
	jar, _ := cookiejar.New(nil)
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
	c2 := &http.Client{Timeout: 20 * time.Second, Jar: jar, Transport: tr}
	c2.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		fmt.Printf("  redirect -> %s (cookies on request: %d)\n", hostPath(req.URL), len(req.Cookies()))
		if len(via) >= 10 { return http.ErrUseLastResponse }
		return nil
	}
	req2, _ := http.NewRequest("GET", loc, nil)
	req2.Header.Set("Cookie", fmt.Sprintf("userId=%s; passToken=%s; deviceId=%s", userID, passToken, deviceID))
	res2, err := c2.Do(req2)
	if err != nil { fmt.Println("step2 err:", err); return }
	b2, _ := io.ReadAll(res2.Body); res2.Body.Close()
	fmt.Printf("step2 final status=%d final=%s bodyLen=%d\n", res2.StatusCode, hostPath(res2.Request.URL), len(b2))
	fmt.Printf("  finalURL queryKeys=")
	for k := range res2.Request.URL.Query() { fmt.Printf("%s ", k) }
	fmt.Println()
	fmt.Printf("  final Set-Cookie names: ")
	for _, ck := range res2.Cookies() { fmt.Printf("%s ", ck.Name) }
	fmt.Println()
	fmt.Printf("  jar cookies for account.xiaomi.com: ")
	au, _ := url.Parse("https://account.xiaomi.com/")
	for _, ck := range jar.Cookies(au) { fmt.Printf("%s ", ck.Name) }
	fmt.Println()
	fmt.Printf("  Extension-Pragma present=%v\n", res2.Header.Get("Extension-Pragma") != "")
	prefixLen := len(strings.TrimSpace(string(b2)))
	if prefixLen > 80 { prefixLen = 80 }
	fmt.Printf("  bodyPrefix=%q\n", strings.TrimSpace(string(b2))[:prefixLen])

	// Also print body JSON keys if it is JSON (no values).
	bt := strings.TrimPrefix(strings.TrimSpace(string(b2)), "&&&START&&&")
	var bj map[string]any
	if json.Unmarshal([]byte(bt), &bj) == nil {
		fmt.Printf("  body JSON keys: ")
		for k := range bj { fmt.Printf("%s ", k) }
		fmt.Println()
		for _, k := range []string{"code", "description", "result", "desc", "notificationUrl", "captchaUrl"} { if x, ok := bj[k]; ok { fmt.Printf("    %s=%v\n", k, x) } }
	}
	_ = sha1.New
	_ = base64.StdEncoding
}
