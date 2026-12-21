package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
)

// Contract v1.1 (a screen always opens): the app's settings, read where
// they are, and still pictures of its screens, taken in the container.

// SettingsFiles are the .env files a dev server reads, in the order later
// ones win.
var SettingsFiles = []string{".env", ".env.development", ".env.local", ".env.development.local"}

// CleanDir checks an app folder in the repository: relative, no "..".
func CleanDir(dir string) (string, bool) {
	if dir == "" || dir == "." {
		return "", true
	}
	c := path.Clean(dir)
	if strings.HasPrefix(c, "/") || c == ".." || strings.HasPrefix(c, "../") || strings.ContainsAny(c, "\x00\n\\") {
		return "", false
	}
	return c, true
}

// settingsScript: $1 the clone, $2 the app's folder. Each settings file, a
// regular file in the folder: its name, NUL, at most 256 KiB, NUL.
const settingsScript = `cd "$1" || exit 1
[ -z "$2" ] || cd "./$2" || exit 0
for f in ` + ".env .env.development .env.local .env.development.local" + `; do
  if [ -f "$f" ] && [ ! -L "$f" ]; then printf '%s\0' "$f"; head -c 262144 "$f" | tr -d '\0'; printf '\0'; fi
done
exit 0
`

// SettingsFile is one .env file: its variables' names, and their values
// (never shown, logged or stored by Brine).
type SettingsFile struct {
	Name string   `json:"name"`
	Vars []string `json:"vars"`
}

// Settings reads the app's .env files. vars merges them, later files
// winning. Values only go to Vicent, when the person said yes.
func (w Workspace) Settings(ctx context.Context, dir string) (files []SettingsFile, vars map[string]string, err error) {
	dir, ok := CleanDir(dir)
	if !ok {
		return nil, nil, fmt.Errorf("%w: bad folder", ErrBadRequest)
	}
	r, err := w.Exec(ctx, []string{"sh", "-c", settingsScript, "brine-vicent", w.Dir, dir}, env.ExecOpts{Timeout: 20 * time.Second, MaxBytes: 2 << 20})
	if err != nil {
		return nil, nil, err
	}
	if r.Code != 0 {
		// Never the script's output in an error: it may hold values.
		return nil, nil, errors.New("could not read the app's settings")
	}
	vars = map[string]string{}
	parts := strings.Split(string(r.Stdout), "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		name := parts[i]
		known := false
		for _, s := range SettingsFiles {
			known = known || s == name
		}
		if !known {
			continue
		}
		f := SettingsFile{Name: name, Vars: []string{}}
		for k, v := range parseDotenv(parts[i+1]) {
			vars[k] = v
			f.Vars = append(f.Vars, k)
		}
		sort.Strings(f.Vars)
		files = append(files, f)
	}
	return files, vars, nil
}

var varName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]{0,127}$`)

// parseDotenv reads KEY=VALUE lines: comments, "export ", quotes. At most
// 300 variables of 32 KiB.
func parseDotenv(s string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !varName.MatchString(k) || len(out) >= 300 {
			continue
		}
		v = strings.TrimSpace(v)
		switch {
		case len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0]:
			q := v[0]
			v = v[1 : len(v)-1]
			if q == '"' {
				v = strings.NewReplacer(`\n`, "\n", `\"`, `"`, `\\`, `\`).Replace(v)
			}
		default:
			if i := strings.Index(v, " #"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
		}
		if len(v) <= 32<<10 {
			out[k] = v
		}
	}
	return out
}

// stillJS takes every picture: node drives the image's headless Chrome
// over its pipe (no port opens; no sandbox: the container is the sandbox,
// as for brine-browser-mcp). The person's cookies ("a=b; c=d", as the
// preview sent them to this server; empty for none) come on stdin, never in
// argv, a file or a log. argv: brine-still port path w h. Exit 7: the page
// is broken (it answered 5xx or shows a dev server's error overlay), so it
// gets no picture; 8: it did not load (no server).
const stillJS = `const {spawn}=require('child_process'),fs=require('fs'),os=require('os'),path=require('path');
const [,,port,page,w,h]=process.argv;
let jar='';process.stdin.on('data',d=>jar+=d).on('end',()=>run().catch(()=>process.exit(6)));
async function run(){
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'still-'));
  const done=c=>{try{chrome.kill('SIGKILL')}catch{};try{fs.rmSync(dir,{recursive:true,force:true})}catch{};process.exit(c)};
  setTimeout(()=>done(6),40000);
  const chrome=spawn('/opt/chrome-headless-shell/chrome',['--headless','--no-sandbox','--disable-gpu','--hide-scrollbars','--mute-audio','--no-first-run',
    '--user-data-dir='+dir+'/profile','--remote-debugging-pipe','about:blank'],{stdio:['ignore','ignore','ignore','pipe','pipe']});
  chrome.on('error',()=>done(5));
  const out=chrome.stdio[3],inp=chrome.stdio[4];let id=0,buf='';const waits={};let loaded=null;
  const send=(method,params,sessionId)=>new Promise((ok,bad)=>{const i=++id;waits[i]=m=>m.error?bad(m.error):ok(m.result);out.write(JSON.stringify({id:i,method,params:params||{},sessionId})+'\0')});
  inp.on('data',d=>{buf+=d;let k;while((k=buf.indexOf('\0'))>=0){const m=JSON.parse(buf.slice(0,k));buf=buf.slice(k+1);
    if(m.id&&waits[m.id]){waits[m.id](m);delete waits[m.id]}else if(m.method==='Page.loadEventFired'&&loaded)loaded();
    else if(m.method==='Network.responseReceived'&&m.params.type==='Document'&&m.params.frameId===targetId)status=m.params.response.status}});
  let status=0,targetId;
  ({targetId}=await send('Target.createTarget',{url:'about:blank'}));
  const {sessionId:s}=await send('Target.attachToTarget',{targetId,flatten:true});
  const url='http://localhost:'+port;
  const cookies=jar.split(';').map(c=>c.trim()).filter(Boolean).map(c=>{const i=c.indexOf('=');return {name:i<0?c:c.slice(0,i),value:i<0?'':c.slice(i+1),url}}).filter(c=>c.name);
  if(cookies.length)await send('Network.setCookies',{cookies},s);
  jar='';
  await send('Emulation.setDeviceMetricsOverride',{width:+w,height:+h,deviceScaleFactor:1,mobile:+w<600},s);
  await send('Page.enable',{},s);await send('Network.enable',{},s);
  const load=new Promise(r=>{loaded=r;setTimeout(r,15000)});
  const nav=await send('Page.navigate',{url:url+page},s);
  if(nav.errorText)done(8);
  await load;await new Promise(r=>setTimeout(r,1500));
  if(status>=500)done(7);
  const {result}=await send('Runtime.evaluate',{expression:overlay,returnByValue:true},s);
  if(result&&result.value)done(7);
  const {data}=await send('Page.captureScreenshot',{format:'png'},s);
  process.stdout.write(Buffer.from(data,'base64'),()=>done(0));
}
const overlay='('+(()=>{const q=x=>document.querySelector(x);
  if(q('vite-error-overlay')||q('#webpack-dev-server-client-overlay'))return true;
  for(const n of document.querySelectorAll('nextjs-portal')){const r=n.shadowRoot;
    if(r&&r.querySelector('[data-nextjs-dialog],[data-nextjs-error-overlay],[data-nextjs-dialog-overlay]'))return true}
  return !!q('#nuxt-error-dev,.nuxt-error-page,astro-error-overlay')})+')()';`

// ErrBrokenPage: the page answered 5xx or shows a dev server's error
// overlay; it gets no picture. A page that does not load is another error.
var ErrBrokenPage = errors.New("the page is broken")

// MaxStill bounds one picture.
const MaxStill = 8 << 20

// Still is a PNG of the session's page at path on port. cookie, when the
// person's preview of that port carries any, is sent with the page's
// requests, as their own browser does ("" for none); it goes on stdin only.
func (w Workspace) Still(ctx context.Context, port int, p string, width, height int, cookie string) ([]byte, error) {
	if port < 1 || port > 65535 || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, " \t\r\n\\'\"`$") {
		return nil, fmt.Errorf("%w: bad page", ErrBadRequest)
	}
	if strings.ContainsAny(cookie, "\r\n\x00") {
		cookie = ""
	}
	argv := []string{"node", "-e", stillJS, "brine-still", strconv.Itoa(port), p, strconv.Itoa(width), strconv.Itoa(height)}
	r, err := w.Exec(ctx, argv, env.ExecOpts{Timeout: time.Minute, MaxBytes: MaxStill + 1, Stdin: strings.NewReader(cookie)})
	if err != nil {
		return nil, err
	}
	if r.Code == 7 {
		return nil, ErrBrokenPage
	}
	if r.Code != 0 || r.Truncated || !bytes.HasPrefix(r.Stdout, []byte("\x89PNG\r\n\x1a\n")) {
		return nil, errors.New("no picture of the page")
	}
	return r.Stdout, nil
}
