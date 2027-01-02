#!/bin/bash
# Runs inside the lab container, as root, with the swaplive binary at /root/swaplive.
set -u
export HOME=/root
SL=/root/swaplive
WORK=/root/work
FAILS=0
mkdir -p "$WORK"

pass() { echo "PASS  $1"; }
fail() { echo "FAIL  $1"; FAILS=$((FAILS + 1)); }
check() { local name=$1; shift; if "$@"; then pass "$name"; else fail "$name"; fi; }
contains() { grep -q -- "$2" <<<"$1"; }
absent() { ! grep -q -- "$2" <<<"$1"; }

say() { curl -s --max-time 5 -H "Host: $1" "http://127.0.0.1${2:-/}"; }
live_units() { systemctl list-units --plain --no-legend --state=active "swaplive-$1.*" | wc -l; }
settle() { sleep "${1:-14}"; }
# Every unit of an app that systemd knows, also one that it waits to start again.
units_of() { systemctl list-units --plain --no-legend --all "swaplive-$1.*.service" | awk '{print $1}'; }
one_unit() { [ "$(units_of "$1" | wc -l)" -eq 1 ] || { units_of "$1"; return 1; }; }
shop_answers() { for _ in $(seq 1 "$2"); do [ "$(say shop.test)" = "$1" ] && return 0; sleep 1; done; $SL apps; units_of shop; return 1; }

newrepo() { # name
  rm -rf "$WORK/$1"; cp -r /root/app "$WORK/$1"; cd "$WORK/$1" || exit 1
  git init -q && git add -A && git commit -qm "First version" && git remote add live "ship@localhost:$1"
}
commit() { # version [mode] [message]
  echo "$1" > version.txt; echo "${2:-ok}" > mode.txt; git add -A; git commit -qm "${3:-Version $1}"
}
push() { git push live main > "$WORK/push.out" 2>&1; local code=$?; PUSH=$(cat "$WORK/push.out"); return $code; }
loadstart() { python3 /root/load.py 127.0.0.1 80 "$1" "$2" "$3" "${4:-8}" > "$WORK/load-$5.out" 2>&1 & echo $! > "$WORK/load-$5.pid"; }
loadend() { wait "$(cat "$WORK/load-$1.pid")"; LOAD=$(cat "$WORK/load-$1.out"); }

setup() {
  systemctl enable --now ssh
  ssh-keyscan -q localhost 127.0.0.1 ::1 >> /root/.ssh/known_hosts 2>/dev/null
  git config --global user.email t@t; git config --global user.name t; git config --global init.defaultBranch main
  git config --global --add safe.directory '*'
  $SL install --key /root/.ssh/id_ed25519.pub > "$WORK/install.out" 2>&1; check "install" test $? -eq 0
  $SL apps add shop shop.test | head -1
  $SL apps add other other.test | head -1
}

s_first() {
  newrepo shop
  push; check "first push succeeds" test $? -eq 0
  check "first push prints how it went" contains "$PUSH" "started on trial, GET /health 200"
  check "first version answers" test "$(say shop.test)" = v1
  check "runs as its own user" test "$(say shop.test /uid)" != 0
}

s_bad_versions() {
  cd "$WORK/shop" || exit 1
  commit v2; push; check "good second version" test $? -eq 0
  loadstart shop.test 40 /slow 8 bad
  for mode in exit 500 hang; do
    commit v3 $mode "Broken $mode"; push
    check "broken version ($mode) is refused" test $? -ne 0
    check "($mode) says what went wrong" contains "$PUSH" "release .* failed"
    check "($mode) says the old one still serves" contains "$PUSH" "still serves"
    check "($mode) leaves one unit running" test "$(live_units shop)" -eq 1
  done
  echo "$PUSH" | tail -8
  loadend bad; echo "$LOAD"
  check "old version served every request during three broken pushes" contains "$LOAD" "failed 0"
  check "only the old version answered" absent "$LOAD" "v3"
  git reset -q --hard HEAD~3
}

s_fifty() {
  cd "$WORK/shop" || exit 1
  loadstart shop.test 400 /slow 6 slow; loadstart shop.test 400 /upload 4 up
  local bad=0
  for i in $(seq 1 50); do
    commit "w$i"; push || { bad=$((bad + 1)); echo "$PUSH" | tail -3; }
  done
  touch "$WORK/stop"
  loadend slow; local slow=$LOAD; loadend up; rm -f "$WORK/stop"
  echo "$slow"; echo "$LOAD"
  check "50 pushes all succeeded" test $bad -eq 0
  check "no slow request failed during 50 pushes" contains "$slow" "failed 0"
  check "no upload failed during 50 pushes" contains "$LOAD" "failed 0"
}

ssh_ship() { ssh -o BatchMode=yes ship@localhost "$@"; }
liveno() { $SL releases shop | awk '$1 == "*" { print $2 }'; }

s_back() {
  cd "$WORK/shop" || exit 1
  commit r1; push; commit r2; push
  local n; n=$(liveno)
  out=$($SL back shop 2>&1); check "back succeeds" test $? -eq 0
  check "back serves the earlier release" test "$(say shop.test)" = r1
  check "the star moved" test "$(liveno)" -eq $((n - 1))
  $SL back shop "$n" > /dev/null 2>&1; check "going forward by number works" test "$(say shop.test)" = r2
  commit r3; push; n=$(liveno)
  systemctl stop "$(systemctl list-units --plain --no-legend --state=active "swaplive-shop.$n-*" | awk '{print $1}')"
  check "the new version is broken (stopped)" test "$(say shop.test /health)" != ok
  $SL back shop > /dev/null 2>&1; check "back works when the new version is broken" test "$(say shop.test)" = r2
  check "ssh back works" test "$(ssh_ship releases shop | wc -l)" -ge 3
  # a release with a migration step
  sed -i 's/^drain.*/&\nmigrate = "echo migrating; touch $DATA_DIR\/migrated"/' ship.toml; commit r4 ok "Add a column"; push
  check "the migration ran" test -f /var/lib/swaplive/apps/shop/data/migrated
  check "releases marks it" contains "$($SL releases shop)" "migration"
  out=$($SL back shop 2>&1); local code=$?
  check "back past a migration is refused" test $code -ne 0
  echo "$out"
  check "and says how to go on" contains "$out" "back shop .* anyway"
  check "nothing changed" test "$(say shop.test)" = r4
  local cmd; cmd=$(sed -n 's/.*second word: swaplive //p' <<<"$out")
  $SL $cmd > /dev/null 2>&1; check "the printed command works" test "$(say shop.test)" = r3
  sed -i '/^migrate/d' ship.toml; git commit -qam "No migration"
}

s_ssh() {
  check "ssh releases" contains "$(ssh_ship releases shop)" "*"
  check "ssh refuses a shell" test "$(ssh_ship 'releases shop; id' 2>&1 | grep -c 'uid=')" -eq 0
  check "ssh refuses other commands" contains "$(ssh_ship 'cat /etc/passwd' 2>&1)" "not allowed"
  check "ssh refuses a path trick" contains "$(ssh_ship "git-receive-pack '/etc/passwd'" 2>&1)" "not allowed"
  check "ssh without command shows what works" contains "$(ssh_ship 2>&1)" "releases APP"
  check "a push to an unknown app says so" contains "$(cd "$WORK/shop" && git push ship@localhost:nosuch main 2>&1)" "no such app on this server: nosuch"
}

s_printed() {
  local line; line=$(sed -n 's/.*Back with: \(ssh .*\)/\1/p' "$WORK/push.out" | head -1 | sed 's/ *$//')
  echo "printed: $line"
  local app; app=${line##* }
  echo "before: $($SL releases "${line##* }" | tr '\n' '|')"
  bash -c "$line"; check "the printed back command works as printed" test $? -eq 0
  echo "after: $($SL releases "${line##* }" | tr '\n' '|')"
  check "and it went back" test "$(say "$app.test")" = o1
}

s_secrets() {
  cd "$WORK/shop" || exit 1
  local marker="MARKER-9f3a7c1e-SECRET" multi
  multi=$(printf 'line one %s\nline "two" $HOME \\ back' "$marker")
  printf %s "$marker" | ssh_ship env shop set DB_PASSWORD; check "env set" test $? -eq 0
  printf %s "$multi" | ssh_ship env shop set MULTI > /dev/null
  commit s1; push
  check "the app sees the secret" test "$(say shop.test '/env?name=DB_PASSWORD')" = "$marker"
  check "the app sees a value with quotes and lines unchanged" test "$(say shop.test '/env?name=MULTI')" = "$multi"
  check "env list shows names only" test "$(ssh_ship env shop list | tr '\n' ' ')" = "DB_PASSWORD MULTI "
  commit s2 logexit "Logs the secret"; push; local code=$?
  check "the failing version is refused" test $code -ne 0
  echo "$PUSH" | tail -6
  check "the push output does not show the secret" absent "$PUSH" "$marker"
  check "the push output hid it" contains "$PUSH" '\*\*\*'
  git reset -q --hard HEAD~1
  local hits
  hits=$(grep -rl "$marker" /var/lib/swaplive /etc /root/work/shop /home /var/spool 2>/dev/null | grep -v '/env.json$' | grep -v 'settings.json$' | grep -v 'seen.json$')
  check "the secret is in no other file than the two private ones" test -z "$hits"
  [ -n "$hits" ] && echo "$hits"
  check "settings file is private to root" test "$(stat -c %a:%U /var/lib/swaplive/apps/shop/settings.json)" = "600:root"
  check "release copy is private to the app" contains "$(stat -c %a:%U /var/lib/swaplive/apps/shop/releases/*/env.json | sort -u | tr '\n' ' ')" "400:sl-shop"
  check "no process shows it" test -z "$(ps auxww | grep -F "$marker" | grep -v grep)"
  printf %s "$marker" > "$WORK/pattern"
  check "no command line shows it" test -z "$(cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' ' ' | grep -aF -f "$WORK/pattern")"
  check "no unit shows it" test -z "$(systemctl show 'swaplive-*' 2>/dev/null | grep -F "$marker")"
  check "logs hide it" absent "$($SL logs shop 2>&1)" "$marker"
  check "releases do not show it" absent "$($SL releases shop)" "$marker"
  check "git history does not hold it" test -z "$(cd "$WORK/shop" && git log -p --all | grep -F "$marker")"
  check "the bare repository does not hold it" test -z "$(grep -rF "$marker" /var/lib/swaplive/repos 2>/dev/null)"
  ssh_ship env shop unset MULTI > /dev/null; check "unset works" test "$(ssh_ship env shop list | tr '\n' ' ')" = "DB_PASSWORD "
}

s_isolation() {
  newrepo other; commit o1; push; check "second app is up" test "$(say other.test)" = o1
  local shoppid; shoppid=$(pgrep -u sl-shop -x app | head -1 | sed 's/ *$//')
  for path in /var/lib/swaplive/apps/shop/settings.json "/var/lib/swaplive/apps/shop/releases/$(liveno)/env.json" "/proc/$shoppid/environ" /var/lib/swaplive/repos/shop.git/config /var/lib/swaplive/apps/shop/data /var/lib/swaplive/reserve /var/lib/swaplive/ship/.ssh/authorized_keys; do
    check "the other app cannot read $path" test "$(say other.test "/peek?path=$path")" = denied
  done
  check "the other app is not root" test "$(say other.test /uid)" != 0
  cd "$WORK/other" || exit 1
  sed -i 's/^build.*/build = "id -u; cat \/var\/lib\/swaplive\/apps\/shop\/settings.json; ls \/var\/lib\/swaplive\/repos; go build -o app app.go"/' ship.toml
  commit o2; push; echo "$PUSH" | sed -n 2,8p
  check "a build as the other app reads nothing of the first" absent "$PUSH" "DB_PASSWORD"
  check "a build is not root" absent "$PUSH" "^remote:   0$"
  check "the build was refused its attempts" contains "$PUSH" "Permission denied"
  local shipread; shipread=$(su ship -s /bin/sh -c 'cat /var/lib/swaplive/apps/shop/settings.json' 2>&1)
  check "the deploy user cannot read secrets either" contains "$shipread" "Permission denied"
}

s_diskfull() {
  rm -rf "$WORK/tiny"; mkdir "$WORK/tiny"; cp /root/tiny/* "$WORK/tiny/"; cd "$WORK/tiny" || exit 1
  git init -q && git add -A && git commit -qm "Tiny one" && git remote add live ship@localhost:tiny
  $SL apps add tiny tiny.test > /dev/null
  push; commit t2; push; commit t3; push
  systemctl stop swaplive.service; cp -a /var/lib/swaplive /root/keep
  mount -t tmpfs -o size=20m tmpfs /var/lib/swaplive; cp -a /root/keep/. /var/lib/swaplive/; systemctl start swaplive.service; settle 4
  dd if=/dev/zero of=/var/lib/swaplive/filler bs=64k 2> /dev/null
  truncate -s "$(($(stat -c %s /var/lib/swaplive/filler) - 9437184))" /var/lib/swaplive/filler; df -h /var/lib/swaplive | tail -1
  check "tiny serves t3" test "$(say tiny.test)" = t3
  head -c 6000000 /dev/urandom | base64 > big.txt; git add -A; git commit -qm "A big file" -q; commit t4
  push; local code=$?
  echo "$PUSH"
  check "a push on a full disk is refused" test $code -ne 0
  check "it says the disk is full" contains "$PUSH" "disk of the server is full"
  check "the old one still serves" test "$(say tiny.test)" = t3
  check "the reserve was not used up by a push" test -f /var/lib/swaplive/reserve
  dd if=/dev/zero of=/var/lib/swaplive/filler2 bs=64k 2> /dev/null
  out=$($SL back tiny 2>&1); check "back works on a full disk" test $? -eq 0
  echo "$out" | tail -2
  check "back served the earlier release" test "$(say tiny.test)" = t2
  check "the state shows it" test "$($SL releases tiny | awk '$1 == "*" {print $2}')" -ge 1
  check "the reserve is set aside again after back" test -f /var/lib/swaplive/reserve
  rm -f /var/lib/swaplive/filler /var/lib/swaplive/filler2; dd if=/dev/zero of=/var/lib/swaplive/filler bs=64k 2> /dev/null
  $SL back tiny 3 > /dev/null 2>&1; check "back works a second time on a full disk" test $? -eq 0
  check "and the third time" test "$($SL back tiny 2 > /dev/null 2>&1; echo $?)" -eq 0
  check "the third time served the release asked for" test "$(say tiny.test)" = t2
  rm -f /var/lib/swaplive/filler
}

s_restart() {
  cd "$WORK/shop" || exit 1
  commit q1; push
  local before; before=$(say shop.test)
  sed -i 's/^build.*/build = "sleep 12; go build -o app app.go"/' ship.toml; commit q2
  git push live main > "$WORK/push.out" 2>&1 &
  local pushpid=$!; sleep 5
  kill -9 "$(systemctl show -p MainPID --value swaplive.service)"
  wait $pushpid; check "the push fails when the server is killed" test $? -ne 0
  echo "remote said: $(tail -3 "$WORK/push.out" | tr '\n' '|')"
  settle 20
  check "the old version still serves after the kill" test "$(say shop.test)" = "$before"
  check "one unit runs, the half build is gone" test "$(systemctl list-units --plain --no-legend 'swaplive-shop.*' | wc -l)" -eq 1
  check "no half release is left" test -z "$(grep -L '"status":"\(live\|old\)"' /var/lib/swaplive/apps/shop/releases/*/meta.json)"
  sed -i 's/^build.*/build = "go build -o app app.go"/' ship.toml; commit q3; push; check "a push works again" test "$(say shop.test)" = q3
  $SL back shop > /dev/null; check "back works afterwards" test "$(say shop.test)" = "$before"
}

s_before_reboot() { cd "$WORK/shop" || exit 1; commit b1; push; commit b2; push; echo "live before reboot: $(say shop.test)"; }
s_after_reboot() {
  settle 25
  check "the app answers after a reboot" test "$(say shop.test)" = b2
  check "the second app too" test -n "$(say other.test)"
  $SL back shop > /dev/null 2>&1; check "back works after a reboot" test "$(say shop.test)" = b1
  cd "$WORK/shop" && commit b3 && push; check "a push works after a reboot" test "$(say shop.test)" = b3
}

s_cut() {
  cd "$WORK/shop" || exit 1
  for marker in START receiving building "built in" "started on trial" switched; do
    local old; old=$(say shop.test)
    commit "c-${marker// /}"
    python3 /root/cut.py "$marker" > "$WORK/cut.out" 2>&1
    settle 14
    local now; now=$(say shop.test); local live; live=$($SL releases shop | awk '$1 == "*" {print $5}')
    echo "cut at '$marker': served $now, was $old, live release line subject: $($SL releases shop | awk '$1 == "*"')"
    check "cut at $marker: either the old or the new, never half" test "$now" = "$old" -o "$now" = "c-${marker// /}"
    case "$marker" in building|"built in"|"started on trial") check "cut at $marker: the push was not switched" test "$now" = "$old" ;; esac
    check "cut at $marker: one unit runs" test "$(systemctl list-units --plain --no-legend 'swaplive-shop.*' | wc -l)" -eq 1
    check "cut at $marker: nothing half on disk" test -z "$(grep -L '"status":"\(live\|old\)"' /var/lib/swaplive/apps/shop/releases/*/meta.json)"
    git push live main > /dev/null 2>&1 || true
    settle 3
  done
}

s_update() {
  cd "$WORK/shop" || exit 1
  loadstart shop.test 60 /slow 8 upd
  sleep 5; cp /root/swaplive /root/swaplive2; printf 'x' >> /root/swaplive2
  /root/swaplive2 install --key /root/.ssh/id_ed25519.pub > /dev/null 2>&1; check "install again updates" test $? -eq 0
  sleep 3; touch "$WORK/stop"; loadend upd; rm -f "$WORK/stop"; echo "$LOAD"
  check "updating the server dropped no request" contains "$LOAD" "failed 0"
  commit u1; push; check "a push works after the update" test "$(say shop.test)" = u1
}

s_certs() {
  systemctl start pebble
  for _ in $(seq 1 20); do curl -sk https://localhost:15000/roots/0 > "$WORK/pebble-root.pem" && grep -q BEGIN "$WORK/pebble-root.pem" && break; sleep 1; done
  echo "127.0.0.1 shop.test other.test evil.test" >> /etc/hosts
  $SL install --key /root/.ssh/id_ed25519.pub --https :443 --acme-ca https://localhost:14000/dir --acme-root /opt/pebble/test/certs/pebble.minica.pem --acme-email lab@example.test > "$WORK/install2.out" 2>&1
  check "install with certificates" test $? -eq 0
  sleep 3
  out=$(curl -sS --max-time 40 --cacert "$WORK/pebble-root.pem" https://shop.test/ 2>&1)
  check "https answers with a certificate from the test authority" test -n "$out"
  echo "served over https: $out"
  check "a normal http request is sent to https" test "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: shop.test' http://127.0.0.1/x)" = 308
  check "the redirect names the same page" contains "$(curl -s -D - -o /dev/null http://shop.test/x?y=1 | tr A-Z a-z)" "location: https://shop.test/x?y=1"
  check "a name that no app has gets no certificate" test "$(curl -s --max-time 20 --cacert "$WORK/pebble-root.pem" -o /dev/null -w '%{http_code}' https://evil.test/)" = 000
  local serial1; serial1=$(echo | openssl s_client -connect 127.0.0.1:443 -servername shop.test 2>/dev/null | openssl x509 -noout -serial)
  systemctl restart swaplive.service; sleep 3
  local serial2; serial2=$(echo | openssl s_client -connect 127.0.0.1:443 -servername shop.test 2>/dev/null | openssl x509 -noout -serial)
  check "the certificate is kept over a restart" test -n "$serial1" -a "$serial1" = "$serial2"
  echo "serial $serial1 then $serial2"
  check "certificates are stored by swaplive only below its own directory" test -d /var/lib/swaplive/certs
  cd "$WORK/shop" || exit 1
  $SL apps add nohere nohere.test > /dev/null
  sleep 40
  check "a new name is asked for without any visitor" contains "$($SL apps)" "nohere.test: certificate failing"
  check "http for a name without a certificate is not sent to https" test "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: nohere.test' http://127.0.0.1/)" != 308
  curl -sk --max-time 40 --resolve nohere.test:443:127.0.0.1 https://nohere.test/ > /dev/null 2>&1; sleep 2
  local first; first=$($SL apps | grep -o 'failing ([0-9]* tries)')
  curl -sk --max-time 40 --resolve nohere.test:443:127.0.0.1 https://nohere.test/ > /dev/null 2>&1; sleep 2
  apps_out=$($SL apps); echo "$apps_out"
  check "the list says why the certificate fails" contains "$apps_out" "nohere.test: certificate failing"
  check "the second visit did not ask the authority again" contains "$apps_out" "$first"
  systemctl restart swaplive.service; sleep 3
  curl -sk --max-time 40 --resolve nohere.test:443:127.0.0.1 https://nohere.test/ > /dev/null 2>&1; sleep 2
  check "the pause survives a restart" contains "$($SL apps)" "$first"
  commit tls1; push; check "a push still works with certificates" test "$(curl -s --cacert "$WORK/pebble-root.pem" https://shop.test/)" = tls1
}

s_timing() {
  cd "$WORK/shop" || exit 1
  commit tm1; push; commit tm2; push
  local start end
  start=$(date +%s.%N); $SL back shop > /dev/null; end=$(date +%s.%N)
  echo "back took $(echo "$end - $start" | bc 2> /dev/null || python3 -c "print($end - $start)") s"
  check "back takes under 2 seconds" python3 -c "import sys; sys.exit(0 if $end - $start < 2 else 1)"
  echo "memory of the server process: $(systemctl show -p MemoryCurrent --value swaplive.service) bytes"
  check "the server process uses under 40 MB" test "$(systemctl show -p MemoryCurrent --value swaplive.service)" -lt 41943040
  local before after
  before=$(python3 -c "import time,http.client; c=http.client.HTTPConnection('127.0.0.1',80); t=time.time(); [ (c.request('GET','/',headers={'Host':'shop.test'}), c.getresponse().read()) for _ in range(500)]; print((time.time()-t)/500*1000)")
  after=$(python3 -c "import time,http.client; ports=[p for p in __import__('subprocess').check_output(['ss','-ltnH']).decode().split() if p.startswith('127.0.0.1:')]; port=int(ports[0].split(':')[1]); c=http.client.HTTPConnection('127.0.0.1',port); t=time.time(); [ (c.request('GET','/'), c.getresponse().read()) for _ in range(500)]; print((time.time()-t)/500*1000)")
  echo "per request through the proxy: $before ms, straight to the app: $after ms"
}

s_readme() {
  local ip; ip=$(hostname -I | awk '{print $1}')
  ssh-keyscan -q "$ip" >> /root/.ssh/known_hosts 2>/dev/null
  systemctl stop swaplive.service swaplive.socket 2> /dev/null; rm -rf /var/lib/swaplive "$WORK/shop" /usr/local/bin/swaplive
  for u in ship sl-shop sl-other; do userdel "$u" 2> /dev/null; done
  cp /root/swaplive /usr/local/bin/swaplive
  cp /root/.ssh/id_ed25519.pub /root/deploy.pub
  swaplive install --key /root/deploy.pub; check "README: install" test $? -eq 0
  swaplive apps add shop shop.example.com; check "README: apps add" test $? -eq 0
  mkdir -p "$WORK/shop" && cd "$WORK/shop" || exit 1
  sed '1,2d' /root/app/app.go > main.go; printf 'module shop\n\ngo 1.24\n' > go.mod
  printf 'v1\n' > version.txt; printf 'ok\n' > mode.txt
  printf 'build = "go build -o app ."\nstart = "./app"\ncheck = "/health"\n' > ship.toml
  git init -q && git add -A && git commit -qm "Add coupons" && git remote add live "ship@$ip:shop"
  git push live main 2>&1 | tee "$WORK/readme-push.out"; check "README: git push" test "${PIPESTATUS[0]}" -eq 0
  check "README: the push output has the shape of the example" contains "$(cat "$WORK/readme-push.out")" "switched. 0 requests failed so far."
  echo v2 > version.txt; git commit -qam "Fix address form"; git push live main > "$WORK/readme-push2.out" 2>&1
  check "README: the second push prints the back command" contains "$(cat "$WORK/readme-push2.out")" "Back with: ssh ship@$ip back shop"
  ssh "ship@$ip" releases shop; check "README: releases" test $? -eq 0
  ssh "ship@$ip" releases shop --json | python3 -c "import json,sys; d=json.load(sys.stdin); assert d[0]['live'] and d[0]['release']==2"; check "README: releases --json" test $? -eq 0
  ssh "ship@$ip" back shop; check "README: back" test $? -eq 0
  ssh "ship@$ip" back shop 2; check "README: back by number, forward" test $? -eq 0
  ssh "ship@$ip" logs shop 200 > /dev/null; check "README: logs" test $? -eq 0
  printf %s "a value" | ssh "ship@$ip" env shop set DB_PASSWORD; check "README: env set" test $? -eq 0
  check "README: env list" test "$(ssh "ship@$ip" env shop list)" = DB_PASSWORD
  ssh "ship@$ip" env shop unset DB_PASSWORD; check "README: env unset" test $? -eq 0
  swaplive apps remove shop shop; check "README: apps remove" test $? -eq 0
  check "README: apps remove took the user and the repository" test -z "$(getent passwd sl-shop)$(ls /var/lib/swaplive/repos)"
  check "README: --help exits 0" swaplive --help > /dev/null
  swaplive nonsense 2> /dev/null; check "README: wrong usage exits 2" test $? -eq 2
  swaplive --version
}

s_port() {
  systemctl disable --now swaplive.socket swaplive.service 2> /dev/null; sleep 1
  python3 -m http.server 80 --bind 0.0.0.0 > /dev/null 2>&1 &
  local holder=$!; sleep 1
  out=$($SL install --key /root/.ssh/id_ed25519.pub 2>&1); local code=$?
  echo "$out"
  check "install refuses when port 80 is held" test $code -ne 0
  check "it names the program" contains "$out" "python3"
  check "it names the way out" contains "$out" "--http 127.0.0.1:8080"
  check "nothing was enabled" test "$(systemctl is-enabled swaplive.socket 2>&1)" != enabled
  check "the other program still answers" test "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1/)" = 200
  kill $holder
  sleep 1
  $SL install --key /root/.ssh/id_ed25519.pub > /dev/null 2>&1; check "install works when the port is free again" test $? -eq 0
  sleep 3
}

s_keeps() {
  $SL install --http 127.0.0.1:8081 --key /root/.ssh/id_ed25519.pub > /dev/null 2>&1; check "install on an own port" test $? -eq 0
  sleep 3
  $SL install --key /root/.ssh/id_ed25519.pub > /dev/null 2>&1; check "update without options" test $? -eq 0
  sleep 3
  check "the update kept the own port" contains "$(cat /var/lib/swaplive/config.json)" "127.0.0.1:8081"
  check "sites answer on the own port after the update" test "$(curl -s -H 'Host: shop.test' http://127.0.0.1:8081/)" = "$(say shop.test)" -o -n "$(curl -s -H 'Host: shop.test' http://127.0.0.1:8081/)"
  systemctl restart swaplive.service; sleep 3
  check "and after a restart" test -n "$(curl -s -H 'Host: shop.test' http://127.0.0.1:8081/)"
  $SL install --http :80 --key /root/.ssh/id_ed25519.pub > /dev/null 2>&1; sleep 3
}

s_lost() {
  cd "$WORK/shop" || exit 1
  commit l1; push
  local unit; unit=$(systemctl list-units --plain --no-legend --state=active 'swaplive-shop.*' | awk '{print $1}' | head -1)
  systemctl stop "$unit"
  check "a stopped release shows as not running" contains "$($SL apps)" "not running"
  for _ in $(seq 1 30); do [ "$(say shop.test)" = l1 ] && break; sleep 1; done
  check "the server starts it again by itself" test "$(say shop.test)" = l1
  unit=$(systemctl list-units --plain --no-legend --state=active 'swaplive-shop.*' | awk '{print $1}' | head -1)
  systemctl kill --signal=KILL "$unit"; sleep 8
  check "a killed application is started again" test "$(say shop.test)" = l1
  check "and one unit of it runs" one_unit shop
}

s_crash() {
  cd "$WORK/shop" || exit 1
  commit c1; push
  local unit port n mode
  unit=$(units_of shop | head -1); n=${unit#swaplive-shop.}; n=${n%-*}
  mode=/var/lib/swaplive/apps/shop/releases/$n/src/mode.txt
  # systemd waits longer after every crash, so the server also looks while nothing runs.
  for i in 1 2 3 4 5 6 7; do
    systemctl kill --signal=KILL "$unit"; sleep 1
    check "crash $i: the site answers again" shop_answers c1 90
    sleep 7
    check "crash $i: one unit runs" one_unit shop
  done
  # Something that the application needs is away for a while.
  for away in 8 15 21; do
    echo exit > "$mode"; systemctl kill --signal=KILL "$(units_of shop | head -1)"; sleep "$away"; echo ok > "$mode"
    check "away for $away s: the site answers again" shop_answers c1 90
    sleep 7
    check "away for $away s: one unit runs" one_unit shop
  done
  unit=$(units_of shop | head -1); port=${unit##*-}; port=${port%.service}
  systemctl kill --signal=KILL "$unit"
  python3 -m http.server "$port" --bind 127.0.0.1 --directory "$WORK" > /dev/null 2>&1 &
  local squatter=$!
  check "another program took the port: the site answers again" shop_answers c1 60
  check "on another port" test "$(units_of shop | head -1)" != "$unit"
  check "with one unit" one_unit shop
  kill $squatter
}

s_migration() {
  cd "$WORK/shop" || exit 1
  commit m1; push
  sed -i 's/^drain.*/&\nmigrate = "touch $DATA_DIR\/migrated"/' ship.toml; commit m2 exit "Migrates and then fails"; push
  check "the push with a failing start is refused" test $? -ne 0
  check "it says the migration did run" contains "$PUSH" "migration step did run"
  out=$($SL back shop 2>&1); local code=$?
  check "going back after it asks for the second word" test $code -ne 0
  check "and says the data does not go back" contains "$out" "data does not go back"
  sed -i '/^migrate/d' ship.toml
}

s_settings() {
  cd "$WORK/shop" || exit 1
  commit s0; push
  printf %s "the good value" | ssh_ship env shop set API_KEY > /dev/null
  printf %s "the wrong value" | ssh_ship env shop set API_KEY > /dev/null
  $SL back shop > /dev/null
  commit s1; push
  check "the rolled back setting does not return with the next push" test "$(say shop.test '/env?name=API_KEY' | tr ' ' _)" = the_good_value
  check "logs hide a value that was set once" absent "$($SL logs shop)" "the wrong value"
  cat > ship.toml <<'TOML'
build = "go build -o app app.go && test -z \"$(cat ../env.json ../../*/env.json ../../settings.json 2>/dev/null)\""
start = "./app"
check = "/health"
check_timeout = 8
drain = 10
TOML
  commit s2; push; check "the build sees no settings of any release" test $? -eq 0
  echo "$PUSH" | tail -2
}

s_remove() {
  check "apps remove is refused over ssh" contains "$(ssh_ship apps remove other other 2>&1)" "as root on the server"
  check "apps add is refused over ssh" contains "$(ssh_ship apps add x x.test 2>&1)" "as root on the server"
  echo precious > /var/lib/swaplive/apps/other/data/customers.db
  $SL apps remove other other > /dev/null; check "remove on the server" test $? -eq 0
  check "a copy of the data was kept" test -n "$(ls /var/lib/swaplive/removed/other-*/customers.db 2> /dev/null)"
}

s_damaged() {
  cp /var/lib/swaplive/apps/shop/app.json "$WORK/app.json.keep"
  : > /var/lib/swaplive/apps/shop/app.json
  $SL apps add third third.test > /dev/null 2>&1
  systemctl restart swaplive.service; sleep 4
  check "the list names the damaged app and still lists the others" contains "$($SL apps)" "damaged"
  check "another app keeps answering" test -n "$(say third.test)" -o "$(curl -s -o /dev/null -w %{http_code} -H 'Host: third.test' http://127.0.0.1/)" = 503
  cp "$WORK/app.json.keep" /var/lib/swaplive/apps/shop/app.json
  systemctl restart swaplive.service; sleep 6
  check "the repaired app answers again" test -n "$(say shop.test)"
}

s_handover() {
  cd "$WORK/shop" || exit 1
  commit h1; push
  curl -s -o "$WORK/dl.bin" -H 'Host: shop.test' http://127.0.0.1/download &
  local dl=$!; sleep 3
  cp /root/swaplive /root/swaplive3; printf 'y' >> /root/swaplive3
  local start end; start=$(date +%s.%N)
  /root/swaplive3 install --key /root/.ssh/id_ed25519.pub > /dev/null 2>&1 &
  local inst=$!; sleep 2
  start=$(date +%s.%N); out=$(curl -s --max-time 40 -H 'Host: shop.test' http://127.0.0.1/slow); end=$(date +%s.%N)
  echo "a visitor that came during the update waited $(python3 -c "print($end - $start)") s"
  check "a new visitor during the update is answered at once" python3 -c "import sys; sys.exit(0 if $end - $start < 2 and '$out' == 'h1' else 1)"
  wait $inst; check "update while a download runs" test $? -eq 0
  check "the new process is the one that serves" test "$(systemctl show -p MainPID --value swaplive.service)" != "0"
  wait $dl
  check "the download that was running ended by itself, complete" test "$(stat -c %s "$WORK/dl.bin")" -eq 60000
  only_one() { for _ in $(seq 1 45); do [ "$(pgrep -cf 'swaplive serve --root')" -eq 1 ] && return 0; sleep 1; done; pgrep -af 'swaplive serve'; return 1; }
  check "the old process has left" only_one
  commit h2; push; check "a push works after the handover" test "$(say shop.test)" = h2
  # an update while a push is building waits for it
  sed -i 's/^build = .*/build = "sleep 20; go build -o app app.go"/' ship.toml; commit h3
  git push live main > "$WORK/slow-push.out" 2>&1 &
  local pushing=$!; sleep 8
  cp /root/swaplive /root/swaplive4; printf 'z' >> /root/swaplive4
  /root/swaplive4 install --key /root/.ssh/id_ed25519.pub > "$WORK/during.out" 2>&1; check "update while a push builds" test $? -eq 0
  wait $pushing; check "the push that was running succeeded" test $? -eq 0
  check "it says that it waited" contains "$(cat "$WORK/during.out")" "waiting:"
  sleep 12
  check "the site serves what was pushed, through the new process" test "$(say shop.test)" = h3
  sed -i 's/^build = .*/build = "go build -o app app.go"/' ship.toml; commit h4; push; check "and the next push works" test "$(say shop.test)" = h4
}

s_keysapp() {
  ssh-keygen -q -t ed25519 -N "" -f /root/k2 < /dev/null > /dev/null
  $SL keys add --key /root/k2.pub --app shop; check "keys add for one app" test $? -eq 0
  $SL keys add --key /root/k2.pub 2> /dev/null; check "keys add without --app or --all is refused" test $? -ne 0
  check "the same key with other rights is said to change nothing" contains "$($SL keys add --key /root/k2.pub --all 2>&1)" "nothing was changed"
  local k2="ssh -i /root/k2 -o IdentitiesOnly=yes -o BatchMode=yes ship@localhost"
  check "a key of shop runs releases for shop" contains "$($k2 releases shop 2>&1)" "*"
  check "it cannot touch another app" contains "$($k2 releases other 2>&1)" "belongs to the application shop only"
  check "it cannot list the apps" contains "$($k2 apps 2>&1)" "belongs to the application shop only"
  cd "$WORK/shop" || exit 1
  commit k1
  check "it cannot push to another app" contains "$(GIT_SSH_COMMAND='ssh -i /root/k2 -o IdentitiesOnly=yes' git push ship@localhost:other main 2>&1)" "belongs to the application shop only"
  GIT_SSH_COMMAND='ssh -i /root/k2 -o IdentitiesOnly=yes' git push ship@localhost:shop main > /dev/null 2>&1; check "it can push to its own" test "$(say shop.test)" = k1
  $SL apps add gone gone.test > /dev/null
  ssh-keygen -q -t ed25519 -N "" -f /root/k3 < /dev/null > /dev/null
  $SL keys add --key /root/k3.pub --app gone > /dev/null
  $SL apps remove gone gone > /dev/null; $SL apps add gone gone.test > /dev/null
  check "the key of a removed app does not open a new one of the same name" contains "$(ssh -i /root/k3 -o IdentitiesOnly=yes -o BatchMode=yes ship@localhost releases gone 2>&1)" "Permission denied"
  check "the other keys still work" contains "$($k2 releases shop 2>&1)" "*"
}

s_domain() {
  $SL apps domain shop shop.test www.shop.test > /dev/null; check "domain change" test $? -eq 0
  check "the new name answers" test -n "$(say www.shop.test)"
  check "the old name still answers" test -n "$(say shop.test)"
  check "domain change is refused over ssh" contains "$(ssh_ship apps domain shop x.test 2>&1)" "as root on the server"
}

s_status() {
  out=$(ssh_ship status shop); echo "$out"
  check "status says what is live" contains "$out" "is live (running)"
  check "status says how the last push ended" contains "$out" "last push"
  cd "$WORK/shop" || exit 1
  commit st1; push; out=$(ssh_ship status shop); echo "$out"
  check "a push over ssh that ran through is seen to its end" absent "$out" "not seen"
}

s_buildenv() {
  cd "$WORK/shop" || exit 1
  printf %s "token-value-1" | ssh_ship env shop set NPM_TOKEN > /dev/null
  printf %s "password-value-2" | ssh_ship env shop set DB_PASSWORD > /dev/null
  cat > ship.toml <<'TOML'
build = "go build -o app app.go && test \"$NPM_TOKEN\" = token-value-1 && test -z \"$DB_PASSWORD\""
build_env = ["NPM_TOKEN"]
start = "./app"
check = "/health"
check_timeout = 8
drain = 10
keep = 2
TOML
  commit b1; push; check "the build saw the marked setting and not the other" test $? -eq 0
  commit b2; push; commit b3; push
  check "only two releases are kept" test "$($SL releases shop | wc -l)" -le 3
  echo "$($SL releases shop)"
}

s_uninstall() {
  python3 -m http.server 8081 --bind 127.0.0.1 > /dev/null 2>&1 &
  local keepme=$!
  echo precious > /var/lib/swaplive/apps/shop/data/customers.db
  $SL uninstall > "$WORK/plan.out" 2>&1; check "uninstall without --yes does nothing" test $? -ne 0
  check "it lists what it would do" contains "$(cat "$WORK/plan.out")" "remove the user ship"
  check "and nothing was removed" test -d /var/lib/swaplive
  $SL uninstall --yes; check "uninstall --yes" test $? -eq 0
  check "the units are gone" test -z "$(ls /etc/systemd/system/swaplive* 2> /dev/null)"
  check "the users are gone" test -z "$(getent passwd ship sl-shop sl-other)"
  check "the directory is gone" test ! -e /var/lib/swaplive
  check "the program is gone" test ! -e /usr/local/bin/swaplive
  check "the data of the apps is kept" test -n "$(ls /var/lib/swaplive-kept-*/shop/customers.db 2> /dev/null)"
  check "no unit of an app runs" test -z "$(systemctl list-units --plain --no-legend 'swaplive-*')"
  check "the port is free again" python3 -c "import socket; s=socket.socket(); s.bind(('0.0.0.0',80))"
  check "the other program was not touched" test "$(curl -s -o /dev/null -w %{http_code} http://127.0.0.1:8081/)" = 200
  kill $keepme
}

main() {
  if [ -z "${NOSETUP:-}" ]; then setup; fi
  for s in "$@"; do "s_$s"; done
  echo "failures: $FAILS"
  exit $((FAILS > 0))
}
main "$@"
