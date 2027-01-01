package object

import (
	"os"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/xorm-io/xorm"
)

func forEachVerificationTestDb(t *testing.T, test func(t *testing.T)) {
	t.Helper()

	t.Run("sqlite", func(t *testing.T) {
		if err := newMagicLinkTestOrmer(t).Engine.Sync2(new(VerificationRecord)); err != nil {
			t.Fatal(err)
		}
		test(t)
	})

	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("TEST_POSTGRES_DSN not set")
		}

		engine, err := xorm.NewEngine("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		previous := ormer
		ormer = &Ormer{Engine: engine}
		t.Cleanup(func() {
			_ = engine.DropTables(new(VerificationRecord))
			_ = engine.Close()
			ormer = previous
		})
		if err = engine.Sync2(new(VerificationRecord)); err != nil {
			t.Fatal(err)
		}
		test(t)
	})
}

func addVerificationTestCode(t *testing.T, dest, code string, age time.Duration) {
	t.Helper()

	if err := AddToVerificationRecord(nil, &Provider{Name: "provider"}, &Organization{Name: "org"}, "192.0.2.1", "Email", dest, code); err != nil {
		t.Fatal(err)
	}
	if _, err := ormer.Engine.Where("code = ?", code).Cols("time").Update(&VerificationRecord{Time: time.Now().Add(-age).Unix()}); err != nil {
		t.Fatal(err)
	}
}

func expectVerificationCode(t *testing.T, dest, code string, want int) {
	t.Helper()

	result, err := CheckVerificationCode(dest, code, "en")
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != want {
		t.Fatalf("code %s: result = %d (%s), want %d", code, result.Code, result.Msg, want)
	}
}

func countVerificationSuccesses(attempts int, attempt func() error) int {
	var wg sync.WaitGroup
	results := make(chan error, attempts)
	start := make(chan struct{})
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- attempt()
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	won := 0
	for err := range results {
		if err == nil {
			won++
		}
	}
	return won
}

func TestVerificationCodeUseDisablesEarlierCodes(t *testing.T) {
	forEachVerificationTestDb(t, func(t *testing.T) {
		addVerificationTestCode(t, "User@example.com", "111111", 2*time.Minute)
		addVerificationTestCode(t, "user@example.com", "222222", time.Minute)
		addVerificationTestCode(t, "other@example.com", "333333", time.Minute)

		unused, err := ormer.Engine.Where("receiver = ? and is_used = ?", "user@example.com", false).Count(&VerificationRecord{})
		if err != nil || unused != 1 {
			t.Fatalf("unused codes after a new one was sent = %d, %v, want 1", unused, err)
		}

		if _, err = ormer.Engine.Where("code = ?", "111111").Cols("is_used").Update(&VerificationRecord{IsUsed: false}); err != nil {
			t.Fatal(err)
		}
		expectVerificationCode(t, "user@example.com", "111111", wrongCodeError)
		expectVerificationCode(t, "user@example.com", "222222", VerificationSuccess)
		if err = ConsumeVerificationCode("user@example.com", "222222", "en"); err != nil {
			t.Fatal(err)
		}

		for _, dest := range []string{"User@example.com", "user@example.com"} {
			for _, code := range []string{"111111", "222222"} {
				expectVerificationCode(t, dest, code, noRecordError)
				if err = ConsumeVerificationCode(dest, code, "en"); err == nil {
					t.Fatalf("code %s was used again for %s", code, dest)
				}
			}
		}
		expectVerificationCode(t, "other@example.com", "333333", VerificationSuccess)
	})
}

func TestVerificationCodeIsConsumedOnceInParallel(t *testing.T) {
	forEachVerificationTestDb(t, func(t *testing.T) {
		addVerificationTestCode(t, "user@example.com", "111111", 0)

		const attempts = 16
		var checked sync.WaitGroup
		checked.Add(attempts)
		won := countVerificationSuccesses(attempts, func() error {
			result, err := CheckVerificationCode("user@example.com", "111111", "en")
			checked.Done()
			checked.Wait()
			if err != nil || result.Code != VerificationSuccess {
				t.Errorf("the check before the use failed: %v, %v", result, err)
			}
			return ConsumeVerificationCode("user@example.com", "111111", "en")
		})
		if won != 1 {
			t.Fatalf("the code was used %d times, want exactly once", won)
		}
	})
}

func TestVerificationCodeOfMfaIsOneTime(t *testing.T) {
	forEachVerificationTestDb(t, func(t *testing.T) {
		mfa := func() *SmsMfa {
			return NewEmailMfaUtil(&MfaProps{MfaType: EmailType, Secret: "user@example.com"})
		}

		addVerificationTestCode(t, "user@example.com", "111111", time.Minute)
		if won := countVerificationSuccesses(8, func() error { return mfa().SetupVerify("111111", "en") }); won != 1 {
			t.Fatalf("the code set MFA up %d times, want exactly once", won)
		}
		expectVerificationCode(t, "user@example.com", "111111", noRecordError)

		addVerificationTestCode(t, "user@example.com", "222222", 0)
		if won := countVerificationSuccesses(8, func() error { return mfa().Verify("222222", "en") }); won != 1 {
			t.Fatalf("the code passed MFA %d times, want exactly once", won)
		}
	})
}

func TestVerificationCodeCheckKeepsTheCode(t *testing.T) {
	forEachVerificationTestDb(t, func(t *testing.T) {
		addVerificationTestCode(t, "user@example.com", "111111", 9*time.Minute)
		expectVerificationCode(t, "user@example.com", "000000", wrongCodeError)
		if err := ConsumeVerificationCode("user@example.com", "000000", "en"); err == nil {
			t.Fatal("a wrong code was used")
		}
		expectVerificationCode(t, "user@example.com", "111111", VerificationSuccess)
		expectVerificationCode(t, "user@example.com", "111111", VerificationSuccess)
		if err := ConsumeVerificationCode("user@example.com", "111111", "en"); err != nil {
			t.Fatal(err)
		}

		addVerificationTestCode(t, "user@example.com", "222222", 11*time.Minute)
		if _, err := ormer.Engine.Where("code = ?", "111111").Delete(&VerificationRecord{}); err != nil {
			t.Fatal(err)
		}
		expectVerificationCode(t, "user@example.com", "222222", timeoutError)
	})
}
