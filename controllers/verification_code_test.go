package controllers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/beego/beego/v2/server/web"
	"github.com/beego/beego/v2/server/web/context"
	"github.com/casdoor/casdoor/object"
	"github.com/casdoor/casdoor/util"
)

func callVerificationTestApi(t *testing.T, action, contentType, body, signedInUser string, call func(c *ApiController)) (*Response, *ApiController) {
	t.Helper()

	request := httptest.NewRequest(http.MethodPost, "/api/"+action, strings.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	recorder := httptest.NewRecorder()

	ctx := context.NewContext()
	ctx.Reset(recorder, request)
	store, err := web.GlobalSessions.SessionStart(recorder, request)
	if err != nil {
		t.Error(err)
		return &Response{}, nil
	}
	ctx.Input.CruSession = store
	ctx.Input.RequestBody = []byte(body)
	_ = request.ParseForm()

	c := &ApiController{}
	c.Init(ctx, "ApiController", action, c)
	if signedInUser != "" {
		c.SetSessionUsername(signedInUser)
	}
	call(c)

	resp := &Response{}
	if err = json.NewDecoder(bytes.NewReader(recorder.Body.Bytes())).Decode(resp); err != nil {
		t.Errorf("unexpected answer %q: %v", recorder.Body.String(), err)
	}
	return resp, c
}

func TestVerificationCodeFlowsUseTheCodeOnce(t *testing.T) {
	initControllerTestDb(t)
	org := "codetest" + util.GenerateId()[:8]

	organization := &object.Organization{
		Owner: "admin", Name: org, DisplayName: org, PasswordType: "plain",
		AccountItems: []*object.AccountItem{{Name: "Email", Visible: true, ViewRule: "Self", ModifyRule: "Self"}},
	}
	if _, err := object.AddOrganization(organization); err != nil {
		t.Fatal(err)
	}
	application := &object.Application{
		Owner:          "admin",
		Name:           "app" + org,
		Organization:   org,
		EnableSignUp:   true,
		EnablePassword: true,
		SigninMethods:  []*object.SigninMethod{{Name: "Verification code", Rule: "All"}},
		SignupItems:    []*object.SignupItem{{Name: "Email", Visible: true, Required: true, Rule: "Normal"}},
	}
	if _, err := object.AddApplication(application, "en"); err != nil {
		t.Fatal(err)
	}
	email := func(name string) string { return name + "@" + org + ".example.com" }
	for _, name := range []string{"login", "forget", "reset", "mfa"} {
		if _, err := object.AddUser(&object.User{Owner: org, Name: name, Email: email(name), EmailVerified: true}, "en"); err != nil {
			t.Fatal(err)
		}
	}

	send := func(dest, code string) {
		t.Helper()
		if err := object.AddToVerificationRecord(nil, &object.Provider{Name: "provider"}, organization, "192.0.2.1", "Email", dest, code); err != nil {
			t.Fatal(err)
		}
	}
	postJson := func(action string, form map[string]string, call func(c *ApiController)) (*Response, *ApiController) {
		body, _ := json.Marshal(form)
		return callVerificationTestApi(t, action, "application/json", string(body), "", call)
	}
	postForm := func(action, user string, form url.Values, call func(c *ApiController)) (*Response, *ApiController) {
		return callVerificationTestApi(t, action, "application/x-www-form-urlencoded", form.Encode(), user, call)
	}
	login := func(dest, code string) *Response {
		resp, _ := postJson("login", map[string]string{"type": "login", "organization": org, "application": application.Name, "username": dest, "code": code, "signinMethod": "Verification code"}, (*ApiController).Login)
		return resp
	}
	expectOnce := func(name string, call func(i int) *Response) {
		t.Helper()
		var wg sync.WaitGroup
		answers := make([]*Response, 8)
		start := make(chan struct{})
		for i := range answers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				answers[i] = call(i)
			}()
		}
		close(start)
		wg.Wait()
		won, messages := 0, []string{}
		for _, resp := range answers {
			if resp.Status == "ok" {
				won++
			}
			messages = append(messages, resp.Msg)
		}
		if won != 1 {
			t.Fatalf("%s: the code passed %d times, want exactly once: %q", name, won, messages)
		}
	}

	send(email("login"), "111111")
	send(email("login"), "222222")
	expectOnce("login", func(int) *Response { return login(email("login"), "222222") })
	for _, code := range []string{"111111", "222222"} {
		if resp := login(email("login"), code); resp.Status == "ok" {
			t.Fatalf("code %s signed in after the use of the last one", code)
		}
	}

	send(email("forget"), "333333")
	verify := func() (*Response, *ApiController) {
		return postJson("verify-code", map[string]string{"organization": org, "name": "forget", "username": email("forget"), "code": "333333"}, (*ApiController).VerifyCode)
	}
	resp, c := verify()
	if resp.Status != "ok" || c.GetSession("verifiedCode") != "333333" || c.GetSession("verifiedUserId") != org+"/forget" {
		t.Fatalf("verify-code: %s %q, the code should be kept in the session for set-password", resp.Status, resp.Msg)
	}
	if resp, _ = verify(); resp.Status == "ok" {
		t.Fatal("verify-code took the code twice")
	}
	send(email("forget"), "333333")
	expectOnce("verify-code", func(int) *Response { resp, _ := verify(); return resp })

	send(email("signup"), "444444")
	for range 2 {
		if resp = login(email("signup"), "444444"); resp.Status != "ok" || resp.Data != object.NextSignup {
			t.Fatalf("sign-in of a new address: %s %q %v, want the %s step", resp.Status, resp.Msg, resp.Data, object.NextSignup)
		}
	}
	expectOnce("signup", func(i int) *Response {
		resp, _ := postJson("signup", map[string]string{"organization": org, "application": application.Name, "username": fmt.Sprintf("signup%d", i), "email": email("signup"), "emailCode": "444444"}, (*ApiController).Signup)
		return resp
	})
	if resp = login(email("signup"), "444444"); resp.Status == "ok" {
		t.Fatal("the signup code signed in")
	}

	send(email("new"), "555555")
	expectOnce("reset-email-or-phone", func(int) *Response {
		resp, _ := postForm("reset-email-or-phone", org+"/reset", url.Values{"type": {"email"}, "dest": {email("new")}, "code": {"555555"}}, (*ApiController).ResetEmailOrPhone)
		return resp
	})

	send(email("mfa"), "666666")
	expectOnce("mfa/setup/verify", func(int) *Response {
		resp, _ := postForm("mfa/setup/verify", org+"/mfa", url.Values{"mfaType": {object.EmailType}, "owner": {org}, "name": {"mfa"}, "dest": {email("mfa")}, "passcode": {"666666"}}, (*ApiController).MfaSetupVerify)
		return resp
	})
	if resp = login(email("mfa"), "666666"); resp.Status == "ok" {
		t.Fatal("the code of the MFA setup signed in")
	}
}
