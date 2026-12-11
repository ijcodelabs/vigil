package errtrack

import (
	"reflect"
	"strings"
	"testing"
)

const goPanic = `panic: runtime error: index out of range [5] with length 3

goroutine 42 [running]:
main.(*Cart).Item(0xc000012345, 0x5)
	/home/build/shop/cart.go:42 +0x1d
main.handler.func1({0x7f8a1c, 0xc0000a2000}, 0xc0000b4000)
	/home/build/shop/main.go:118 +0x8f
net/http.HandlerFunc.ServeHTTP(0x0?, {0x7f8a1c?, 0xc0000a2000?}, 0x0?)
	/usr/local/go/src/net/http/server.go:2220 +0x29
created by net/http.(*Server).Serve in goroutine 1
	/usr/local/go/src/net/http/server.go:3360 +0x485

goroutine 1 [IO wait]:
internal/poll.runtime_pollWait(0x7f, 0x72)
	/usr/local/go/src/runtime/netpoll.go:351 +0x85`

// The same panic from another build: other paths, lines, addresses,
// goroutine and index.
const goPanicOther = `panic: runtime error: index out of range [9] with length 2

goroutine 7 [running]:
main.(*Cart).Item(0xc000099999, 0x9)
	/src/cart.go:40 +0x2a
main.handler.func1({0x7f0000, 0xc000111000}, 0xc000122000)
	/src/main.go:121 +0x90
net/http.HandlerFunc.ServeHTTP(0x0?, {0x7f0000?, 0xc000111000?}, 0x0?)
	/opt/go/src/net/http/server.go:2222 +0x29
created by net/http.(*Server).Serve in goroutine 3
	/opt/go/src/net/http/server.go:3361 +0x485`

const pyTrace = `ERROR:shop.views:checkout failed
Traceback (most recent call last):
  File "/srv/shop/venv/lib/python3.12/site-packages/django/core/handlers/base.py", line 197, in _get_response
    response = wrapped_callback(request, *callback_args, **callback_kwargs)
  File "/srv/shop/app/views.py", line 31, in checkout
    total = int(request.POST["amount"])
            ^^^^^^^^^^^^^^^^^^^^^^^^^^^
ValueError: invalid literal for int() with base 10: 'abc'`

const pyTraceOther = `ERROR:shop.views:checkout failed
Traceback (most recent call last):
  File "/app/lib/python3.12/site-packages/django/core/handlers/base.py", line 199, in _get_response
    response = wrapped_callback(request, *callback_args, **callback_kwargs)
  File "/app/app/views.py", line 33, in checkout
    total = int(request.POST["amount"])
ValueError: invalid literal for int() with base 10: '12x'`

const javaTrace = `2026-12-11 10:15:02.123 ERROR [http-nio-8080-exec-3] c.s.CartController - Request failed
java.lang.IllegalStateException: Cart 8812 is closed
	at com.shop.cart.Cart.add(Cart.java:42)
	at com.shop.cart.CartController.lambda$post$0(CartController.java:77)
	at com.shop.cart.CartController$$Lambda$412/0x0000000800c4b040.apply(Unknown Source)
	at java.base/java.util.Optional.map(Optional.java:260)
Caused by: java.sql.SQLException: connection 17 closed
	at com.zaxxer.hikari.pool.ProxyConnection.checkClosed(ProxyConnection.java:515)
	... 12 more`

const javaThread = `Exception in thread "main" java.lang.NullPointerException: Cannot invoke "String.length()" because "s" is null
	at Main.len(Main.java:5)
	at Main.main(Main.java:9)`

const jsTrace = `TypeError: Cannot read properties of undefined (reading 'id')
    at getUser (/app/src/users.js:10:15)
    at async Promise.all (index 0)
    at Layer.handle [as handle_request] (/app/node_modules/express/lib/router/layer.js:95:5)
    at /app/src/server.js:22:3
    at process.processTicksAndRejections (node:internal/process/task_queues:95:5)`

const jsTraceOther = `Uncaught TypeError: Cannot read properties of undefined (reading 'name')
    at getUser (/home/deploy/releases/20261211/src/users.js:12:9)
    at async Promise.all (index 3)
    at Layer.handle [as handle_request] (/home/deploy/releases/20261211/node_modules/express/lib/router/layer.js:95:5)
    at /home/deploy/releases/20261211/src/server.js:25:1
    at process.processTicksAndRejections (node:internal/process/task_queues:95:5)`

func TestParseGo(t *testing.T) {
	e := Parse(goPanic)
	want := Error{Type: "panic", Message: "runtime error: index out of range [5] with length 3", Lang: "go",
		Frames: []string{"main.(*Cart).Item cart.go", "main.handler.func main.go",
			"net/http.HandlerFunc.ServeHTTP server.go", "net/http.(*Server).Serve server.go"}}
	if !reflect.DeepEqual(e, want) {
		t.Errorf("got  %#v\nwant %#v", e, want)
	}
	if e.Title() != "panic: runtime error: index out of range [5] with length 3" {
		t.Errorf("title %q", e.Title())
	}
	if Fingerprint(e, "shop-api") != Fingerprint(Parse(goPanicOther), "shop-api") {
		t.Error("the same panic from another build has another fingerprint")
	}
	if Fingerprint(e, "shop-api") == Fingerprint(e, "billing") {
		t.Error("two services share a fingerprint")
	}
	fatal := Parse("fatal error: concurrent map writes\n\ngoroutine 9 [running]:\nmain.save()\n\t/src/main.go:10 +0x1")
	if fatal.Type != "fatal error" || fatal.Message != "concurrent map writes" || len(fatal.Frames) != 1 {
		t.Errorf("fatal error: %#v", fatal)
	}
	// net/http's recovered panic puts its own words first.
	served := Parse("http: panic serving 192.0.2.7:51234: boom\ngoroutine 5 [running]:\nmain.h()\n\t/src/h.go:3 +0x1")
	if served.Type != "panic" || served.Message != "boom" {
		t.Errorf("panic serving: %#v", served)
	}
}

func TestParsePython(t *testing.T) {
	e := Parse(pyTrace)
	want := Error{Type: "ValueError", Message: "invalid literal for int() with base 10: 'abc'", Lang: "python",
		Frames: []string{"_get_response base.py", "checkout views.py"}}
	if !reflect.DeepEqual(e, want) {
		t.Errorf("got  %#v\nwant %#v", e, want)
	}
	if Fingerprint(e, "shop") != Fingerprint(Parse(pyTraceOther), "shop") {
		t.Error("the same traceback elsewhere has another fingerprint")
	}
	// Another exception raised at the same place is another issue.
	other := strings.Replace(pyTrace, "ValueError: invalid literal for int() with base 10: 'abc'", "KeyError: 'amount'", 1)
	if Fingerprint(Parse(other), "shop") == Fingerprint(e, "shop") {
		t.Error("KeyError and ValueError share a fingerprint")
	}
	chained := `Traceback (most recent call last):
  File "/app/db.py", line 5, in get
    return rows[0]
IndexError: list index out of range

During handling of the above exception, another exception occurred:

Traceback (most recent call last):
  File "/app/api.py", line 9, in handler
    get()
app.errors.NotFound: no such order`
	c := Parse(chained)
	if c.Type != "app.errors.NotFound" || c.Message != "no such order" || len(c.Frames) != 2 {
		t.Errorf("chained: %#v", c)
	}
}

func TestParseJava(t *testing.T) {
	e := Parse(javaTrace)
	want := Error{Type: "java.lang.IllegalStateException", Message: "Cart 8812 is closed", Lang: "java",
		Frames: []string{"com.shop.cart.Cart.add", "com.shop.cart.CartController.lambda$post$",
			"com.shop.cart.CartController$$Lambda$/.apply", "java.base/java.util.Optional.map",
			"caused by java.sql.SQLException", "com.zaxxer.hikari.pool.ProxyConnection.checkClosed"}}
	if !reflect.DeepEqual(e, want) {
		t.Errorf("got  %#v\nwant %#v", e, want)
	}
	again := strings.NewReplacer("8812", "17", ":42)", ":44)", "$412/0x0000000800c4b040", "$97/0x0000000800a00000", "connection 17", "connection 3").Replace(javaTrace)
	if Fingerprint(e, "cart") != Fingerprint(Parse(again), "cart") {
		t.Error("the same exception with other numbers has another fingerprint")
	}
	th := Parse(javaThread)
	if th.Type != "java.lang.NullPointerException" || !strings.HasPrefix(th.Message, "Cannot invoke") || th.Lang != "java" {
		t.Errorf("thread: %#v", th)
	}
}

func TestParseJS(t *testing.T) {
	e := Parse(jsTrace)
	want := Error{Type: "TypeError", Message: "Cannot read properties of undefined (reading 'id')", Lang: "js",
		Frames: []string{"getUser users.js", "Promise.all index", "Layer.handle [as handle_request] layer.js",
			"<anonymous> server.js", "process.processTicksAndRejections task_queues"}}
	if !reflect.DeepEqual(e, want) {
		t.Errorf("got  %#v\nwant %#v", e, want)
	}
	// Another release directory, other lines and another property name:
	// the same fault.
	if Fingerprint(e, "web") != Fingerprint(Parse(jsTraceOther), "web") {
		t.Errorf("JS fingerprint differs:\n%#v\n%#v", e, Parse(jsTraceOther))
	}
	browser := Parse("Error: Request failed with status code 500\n    at createError (https://shop.example.com/static/js/main.3f2a91.js:2:1234)\n    at XMLHttpRequest.l (https://shop.example.com/static/js/main.3f2a91.js:2:9876)")
	if browser.Type != "Error" || browser.Frames[0] != "createError main..js" {
		t.Errorf("browser: %#v", browser)
	}
}

func TestNoStack(t *testing.T) {
	a := Parse(`failed to connect to db at 10.0.0.5:5432 after 3 attempts: dial tcp: i/o timeout (request 7f3a9b2c11)`)
	b := Parse(`failed to connect to db at 10.0.0.9:5432 after 12 attempts: dial tcp: i/o timeout (request 0b1c2d3e4f5)`)
	if a.Frames != nil || a.Lang != "" {
		t.Errorf("no stack, but %#v", a)
	}
	if Fingerprint(a, "shop-api") != Fingerprint(b, "shop-api") {
		t.Errorf("templates differ: %q / %q", Template(a.Message), Template(b.Message))
	}
	c := Parse(`failed to write /var/lib/shop/cache/item-12.json: no space left on device`)
	if Fingerprint(c, "shop-api") == Fingerprint(a, "shop-api") {
		t.Error("two different messages share a fingerprint")
	}
	if k := Parse(`handler failed: KeyError: 'amount'`); k.Type != "KeyError" {
		t.Errorf("inline type: %#v", k)
	}
	// Only the first line of a message without a stack counts.
	if Parse("first line\nsecond line").Message != "first line" {
		t.Error("message is not the first line")
	}
}

func TestTemplate(t *testing.T) {
	for in, want := range map[string]string{
		`user 'bob' not found`:                                        `user <s> not found`,
		`order 5f0c8a1e-1b2c-4d3e-8f90-123456789abc failed`:           `order <id> failed`,
		`open /var/lib/app/data/x.db: permission denied`:              `open <path>: permission denied`,
		`GET https://api.example.com/v1/items?id=3 returned 502`:      `GET <url> returned <n>`,
		`mail to ops@example.com bounced`:                             `mail to <email> bounced`,
		`took 1.53s, limit 1,000   (pid 4411)`:                        `took <n>s, limit <n> (pid <n>)`,
		`object at 0xc000123abc freed twice`:                          `object at <hex> freed twice`,
		`cache key deadbeef12 missing, plain word deadbeef unchanged`: `cache key <hex> missing, plain word deadbeef unchanged`,
	} {
		if got := Template(in); got != want {
			t.Errorf("Template(%q) = %q, want %q", in, got, want)
		}
	}
	// Capped, without splitting a character.
	long := strings.Repeat("é", 400)
	if got := Template(long); len(got) > maxPattern || !strings.HasSuffix(got, "é") {
		t.Errorf("long: %d bytes", len(got))
	}
}

func TestTitle(t *testing.T) {
	for _, c := range []struct {
		e    Error
		want string
	}{
		{Error{Type: "ValueError", Message: "bad"}, "ValueError: bad"},
		{Error{Type: "ValueError"}, "ValueError"},
		{Error{Message: "plain text"}, "plain text"},
		{Error{}, "(empty message)"},
		{Error{Type: "KeyError", Message: "KeyError: 'x' in handler"}, "KeyError: 'x' in handler"},
	} {
		if got := c.e.Title(); got != c.want {
			t.Errorf("%#v: %q, want %q", c.e, got, c.want)
		}
	}
	if n := len([]rune(Error{Message: strings.Repeat("x", 500)}.Title())); n != maxTitle {
		t.Errorf("title of %d runes", n)
	}
}
