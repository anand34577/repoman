#!/usr/bin/env bash
# Runs the real package clients against a RepoMan server, the way docs/repositories.md tells users to.
#
#   scripts/test-clients.sh path/to/repoman [check...]      without names: every check
#
# Needs Linux, Docker, internet access and port 8081; made for CI (.github/workflows/ci.yml), where the other
# clients are preinstalled. Checks run side by side, each in its own directory with its own log.
set -uo pipefail

BIN=$(realpath "$1"); shift
WORK=$(mktemp -d)
HOST=localhost:8081 BASE=http://localhost:8081 PASS=client-test-pass
export WORK HOST BASE PASS

"$BIN" version
RM_ADDR=:8081 RM_DATA_DIR=$WORK/data RM_ADMIN_PASSWORD=$PASS RM_ACCESS_LOG=true "$BIN" serve >"$WORK/server.log" 2>&1 &
SERVER=$!
trap 'kill $SERVER 2>/dev/null; docker rm -f rm-gotify rm-dex >/dev/null 2>&1' EXIT
for _ in $(seq 60); do curl -sf $BASE/healthz >/dev/null && break; sleep 0.5; done

api() { # method path [json]
  curl -sS --fail-with-body -u "admin:$PASS" -X "$1" "$BASE/api$2" -H 'Content-Type: application/json' ${3:+-d "$3"}
}
TOKEN=$(api POST /tokens '{"name":"clients","scope":"full","expiresDays":1}' | jq -r .token)
[ -n "$TOKEN" ] && [ "$TOKEN" != null ] || { echo "no API token"; cat "$WORK/server.log"; exit 1; }
AUTH=http://admin:$TOKEN@$HOST/repository
export TOKEN AUTH

repo() { api POST /repositories "$1" >/dev/null; }
private() { # clients must sign in for these
  for r in "$@"; do api PUT "/repositories/$r" "$(api GET "/repositories/$r" | jq '.private=true')" >/dev/null; done
}
upload() { curl -sS --fail-with-body -u "admin:$TOKEN" --upload-file "$1" "$BASE/repository/$2"; }
in_container() { docker run --rm --network host -v "$PWD:/w" -w /w -e TOKEN -e AUTH -e BASE -e HOST "$@"; }

check_maven() {
  private maven-releases maven-central maven-public
  cat >settings.xml <<X
<settings><mirrors><mirror><id>repoman</id><mirrorOf>*</mirrorOf><url>$BASE/repository/maven-public/</url></mirror></mirrors>
<servers><server><id>repoman</id><username>admin</username><password>$TOKEN</password></server></servers></settings>
X
  mkdir -p src/main/java/demo && echo 'package demo; public class Lib { public static int two() { return 2; } }' >src/main/java/demo/Lib.java
  cat >pom.xml <<X
<project><modelVersion>4.0.0</modelVersion><groupId>com.acme</groupId><artifactId>lib</artifactId><version>1.0</version>
<properties><maven.compiler.source>11</maven.compiler.source><maven.compiler.target>11</maven.compiler.target><project.build.sourceEncoding>UTF-8</project.build.sourceEncoding></properties>
<dependencies><dependency><groupId>org.slf4j</groupId><artifactId>slf4j-api</artifactId><version>2.0.13</version></dependency></dependencies>
<distributionManagement><repository><id>repoman</id><url>$BASE/repository/maven-releases/</url></repository></distributionManagement></project>
X
  mvn -q -B -s settings.xml -Dmaven.repo.local="$PWD/m2" deploy
  if mvn -q -B -s settings.xml -Dmaven.repo.local="$PWD/m2" deploy >again.log 2>&1; then echo "a release was overwritten"; return 1; fi
  rm -rf m2/com/acme
  mvn -q -B -s settings.xml -Dmaven.repo.local="$PWD/m2" dependency:get -Dartifact=com.acme:lib:1.0
  test -f m2/com/acme/lib/1.0/lib-1.0.jar
}

check_npm() {
  private npm-hosted npm-proxy npm-public
  mkdir lib app
  echo '{"name":"@acme/lib","version":"1.0.0","dependencies":{"left-pad":"1.3.0"}}' >lib/package.json
  echo 'module.exports = require("left-pad")("7", 3, "0")' >lib/index.js
  printf '%s\n' "registry=$BASE/repository/npm-public/" "//$HOST/repository/npm-public/:_authToken=$TOKEN" "//$HOST/repository/npm-hosted/:_authToken=$TOKEN" "cache=$PWD/cache" >npmrc
  export npm_config_userconfig=$PWD/npmrc
  (cd lib && npm publish --registry="$BASE/repository/npm-hosted/")
  if (cd lib && npm publish --registry="$BASE/repository/npm-hosted/" >/dev/null 2>&1); then echo "a version was overwritten"; return 1; fi
  cd app && npm init -y >/dev/null && npm install @acme/lib && test "$(node -p 'require("@acme/lib")')" = 007
  npm ls left-pad && npm audit
}

check_pypi() {
  private pypi-hosted pypi-proxy pypi-public
  python3 -m venv venv && . venv/bin/activate && pip -q install build twine
  mkdir -p pkg/acme_tool && echo 'import six; ok = six.PY3' >pkg/acme_tool/__init__.py
  printf '%s\n' '[project]' 'name = "acme-tool"' 'version = "1.0"' 'dependencies = ["six"]' '[build-system]' 'requires = ["setuptools"]' 'build-backend = "setuptools.build_meta"' >pkg/pyproject.toml
  python -m build -q pkg
  twine upload --non-interactive --repository-url "$BASE/repository/pypi-hosted/" -u admin -p "$TOKEN" pkg/dist/*
  python3 -m venv user && user/bin/pip install --no-cache-dir --index-url "$AUTH/pypi-public/simple/" acme-tool
  user/bin/python -c 'import acme_tool; assert acme_tool.ok'
}

check_docker() {
  private docker-hosted docker-hub
  export DOCKER_CONFIG=$PWD/docker
  echo "$TOKEN" | docker login "$HOST" -u admin --password-stdin
  docker pull -q "$HOST/docker-hub/library/alpine:3.20"
  printf 'FROM %s\nRUN echo hello >/hello\n' "$HOST/docker-hub/library/alpine:3.20" >Dockerfile
  docker build -q -t "$HOST/docker-hosted/team/app:1" .
  docker push -q "$HOST/docker-hosted/team/app:1"
  docker tag "$HOST/docker-hosted/team/app:1" "$HOST/docker-hosted/team/other:1" # its layers are mounted, not uploaded
  docker push -q "$HOST/docker-hosted/team/other:1"
  docker rmi -f "$HOST/docker-hosted/team/app:1" "$HOST/docker-hosted/team/other:1" >/dev/null
  test "$(docker run --rm "$HOST/docker-hosted/team/other:1" cat /hello)" = hello
  # every platform of an image, with another client
  skopeo copy --all --src-tls-verify=false --dest-tls-verify=false --authfile docker/config.json "docker://$HOST/docker-hub/library/busybox:1.36" "docker://$HOST/docker-hosted/mirror/busybox:1.36"
  skopeo inspect --tls-verify=false --authfile docker/config.json --override-arch arm64 --override-os linux "docker://$HOST/docker-hosted/mirror/busybox:1.36" | jq -e '.Architecture=="arm64"'
}

check_helm() {
  export HELM_REGISTRY_CONFIG=$PWD/registry.json
  echo "$TOKEN" | helm registry login "$HOST" -u admin --password-stdin --plain-http || echo "$TOKEN" | helm registry login "$HOST" -u admin --password-stdin --insecure
  helm create demo >/dev/null && helm package demo
  helm push --plain-http demo-0.1.0.tgz "oci://$HOST/docker-hosted/charts"
  mkdir got && helm pull --plain-http "oci://$HOST/docker-hosted/charts/demo" --version 0.1.0 -d got
  cmp demo-0.1.0.tgz got/demo-0.1.0.tgz
}

check_go() { # the go command sends no credentials over plain HTTP, so these repositories stay public
  local mod=git.example.com/acme/lib ver=v1.2.3
  git init -q lib; mkdir app
  printf 'module %s\n\ngo 1.21\n' $mod >lib/go.mod; printf 'package lib\n\nconst Two = 2\n' >lib/lib.go
  git -C lib add . && git -C lib -c user.name=t -c user.email=t@example.com commit -qm lib && git -C lib tag $ver
  git -C lib archive --format=zip --prefix=$mod@$ver/ -o ../lib.zip $ver
  upload lib/go.mod "go-hosted/$mod/@v/$ver.mod"; upload lib.zip "go-hosted/$mod/@v/$ver.zip"
  export GOPROXY=$BASE/repository/go-public/ GONOSUMDB=git.example.com GOFLAGS=-modcacherw GOMODCACHE=$PWD/mod
  cd app && go mod init app && printf 'package main\n\nimport (\n"fmt"\n"%s"\n"rsc.io/quote"\n)\n\nfunc main() { fmt.Println(lib.Two, quote.Hello() != "") }\n' $mod >main.go
  go get $mod@latest rsc.io/quote@v1.5.2 && test "$(go run .)" = "2 true"
}

check_apt() {
  private apt-hosted
  repo '{"name":"debian","format":"apt","type":"proxy","remoteUrl":"http://deb.debian.org/debian","private":true}'
  mkdir -p deb/DEBIAN deb/usr/bin && printf 'Package: acme-tool\nVersion: 1.0\nArchitecture: all\nMaintainer: Test <test@example.com>\nDepends: hello\nDescription: test\n' >deb/DEBIAN/control
  printf '#!/bin/sh\necho acme\n' >deb/usr/bin/acme-tool && chmod 755 deb/usr/bin/acme-tool && dpkg-deb --root-owner-group -b deb acme.deb
  upload acme.deb apt-hosted/
  curl -fsS -u "admin:$TOKEN" "$BASE/repository/apt-hosted/repository.key" -o key.asc
  in_container debian:bookworm sh -euc '
    install -d /etc/apt/keyrings; install -m 644 key.asc /etc/apt/keyrings/repoman.asc
    printf "machine http://$HOST login admin password $TOKEN\n" >/etc/apt/auth.conf.d/repoman.conf
    rm -f /etc/apt/sources.list.d/*
    echo "deb [signed-by=/etc/apt/keyrings/repoman.asc] $BASE/repository/apt-hosted/ stable main" >/etc/apt/sources.list
    echo "deb $BASE/repository/debian bookworm main" >>/etc/apt/sources.list
    apt-get update && apt-get install -y acme-tool && test "$(acme-tool)" = acme && hello'
}

check_yum() {
  private yum-hosted
  mkdir -p top && printf '%%define _build_id_links none\nName: acme-tool\nVersion: 1.0\nRelease: 1\nSummary: test\nLicense: MIT\nBuildArch: noarch\n%%description\ntest\n%%install\nmkdir -p %%{buildroot}/usr/bin\nprintf "#!/bin/sh\\necho acme\\n" >%%{buildroot}/usr/bin/acme-tool\nchmod 755 %%{buildroot}/usr/bin/acme-tool\n%%files\n/usr/bin/acme-tool\n' >acme.spec
  rpmbuild -bb --quiet --define "_topdir $PWD/top" acme.spec
  upload "$(find top/RPMS -name '*.rpm')" yum-hosted/
  curl -fsS -u "admin:$TOKEN" "$BASE/repository/yum-hosted/repository.key" -o key.asc
  printf '[repoman]\nname=RepoMan\nbaseurl=%s/repository/yum-hosted/\nenabled=1\ngpgcheck=0\nrepo_gpgcheck=1\ngpgkey=file:///w/key.asc\nusername=admin\npassword=%s\n' "$BASE" "$TOKEN" >repoman.repo
  in_container fedora:latest sh -euc 'cp repoman.repo /etc/yum.repos.d/ && dnf --repo=repoman install -y acme-tool && test "$(acme-tool)" = acme'
  in_container rockylinux:9 sh -euc 'cp repoman.repo /etc/yum.repos.d/ && dnf --repo=repoman install -y acme-tool && test "$(acme-tool)" = acme'
}

check_conda() {
  private conda-hosted conda-forge
  mkdir -p p/info p/share && echo acme >p/share/acme.txt
  echo '{"name":"acme-data","version":"1.0","build":"0","build_number":0,"depends":["tzdata"],"subdir":"noarch","noarch":"generic","arch":null,"platform":null}' >p/info/index.json
  echo share/acme.txt >p/info/files
  jq -n --arg s "$(sha256sum p/share/acme.txt | cut -d' ' -f1)" '{paths_version:1,paths:[{_path:"share/acme.txt",path_type:"hardlink",sha256:$s,size_in_bytes:5}]}' >p/info/paths.json
  tar -C p -cjf acme-data-1.0-0.tar.bz2 info share
  upload acme-data-1.0-0.tar.bz2 conda-hosted/
  in_container condaforge/miniforge3 sh -euc '
    conda create -y -p /env --override-channels -c "$AUTH/conda-hosted" -c "$AUTH/conda-forge" acme-data && test "$(cat /env/share/acme.txt)" = acme && test -d /env/share/zoneinfo
    mamba create -y -p /env2 --override-channels -c "$AUTH/conda-hosted" -c "$AUTH/conda-forge" acme-data && test -f /env2/share/acme.txt'
}

check_cargo() {
  repo '{"name":"crates-hosted","format":"cargo","type":"hosted"}'
  repo '{"name":"crates-io","format":"cargo","type":"proxy","remoteUrl":"https://index.crates.io"}'
  repo '{"name":"crates","format":"cargo","type":"group","members":["crates-hosted","crates-io"]}'
  export CARGO_HOME=$PWD/cargo && mkdir cargo
  cat >cargo/config.toml <<X
[registries.hosted]
index = "sparse+$BASE/repository/crates-hosted/"
[registries.repoman]
index = "sparse+$BASE/repository/crates/"
[registry]
global-credential-providers = ["cargo:token"]
[source.crates-io]
replace-with = "repoman"
X
  echo "$TOKEN" | cargo login --registry hosted
  cargo new -q --lib acme-lib && (cd acme-lib && echo 'pub fn two() -> i32 { 2 }' >src/lib.rs &&
    printf '[package]\nname = "acme-lib"\nversion = "1.0.0"\nedition = "2021"\ndescription = "test"\nlicense = "MIT"\n' >Cargo.toml && cargo publish --allow-dirty --registry hosted)
  cargo new -q app && cd app && printf '\n' >>Cargo.toml && cargo add --registry repoman acme-lib && cargo add itoa@1
  echo 'fn main() { println!("{}", itoa::Buffer::new().format(acme_lib::two())) }' >src/main.rs
  test "$(cargo run -q)" = 2
}

check_dart() {
  repo '{"name":"dart-hosted","format":"pub","type":"hosted","private":true}'
  repo '{"name":"pub-dev","format":"pub","type":"proxy","remoteUrl":"https://pub.dev","private":true}'
  repo '{"name":"dart","format":"pub","type":"group","members":["dart-hosted","pub-dev"],"private":true}'
  mkdir -p lib_pkg/lib app/bin
  printf 'name: acme_lib\nversion: 1.0.0\ndescription: A package that tests publishing.\nenvironment:\n  sdk: ^3.0.0\npublish_to: %s/repository/dart-hosted\n' "$BASE" >lib_pkg/pubspec.yaml
  echo 'int two() => 2;' >lib_pkg/lib/acme_lib.dart; echo '## 1.0.0' >lib_pkg/CHANGELOG.md; echo '# acme' >lib_pkg/README.md; echo MIT >lib_pkg/LICENSE
  printf 'name: app\nenvironment:\n  sdk: ^3.0.0\ndependencies:\n  acme_lib: ^1.0.0\n  path: ^1.8.0\n' >app/pubspec.yaml
  echo "import 'package:acme_lib/acme_lib.dart'; import 'package:path/path.dart'; void main() => print(join('a', '\${two()}'));" >app/bin/app.dart
  in_container dart:stable sh -euc '
    for r in dart-hosted dart; do echo "$TOKEN" | dart pub token add "$BASE/repository/$r"; done
    (cd lib_pkg && dart pub publish --force)
    export PUB_HOSTED_URL=$BASE/repository/dart; cd app && dart pub get && test "$(dart run bin/app.dart)" = a/2'
}

check_huggingface() {
  repo '{"name":"hf","format":"huggingface","type":"hosted","private":true}'
  repo '{"name":"hf-proxy","format":"huggingface","type":"proxy","remoteUrl":"https://huggingface.co","private":true}'
  echo '{"model_type":"acme"}' >config.json
  upload config.json hf/acme/my-model/resolve/main/config.json
  upload config.json hf/acme/my-model/resolve/main/onnx/config.json
  python3 -m venv venv && venv/bin/pip -q install huggingface_hub
  export HF_TOKEN=$TOKEN HF_HOME=$PWD/home HF_HUB_DISABLE_TELEMETRY=1
  HF_ENDPOINT=$BASE/repository/hf venv/bin/python -c 'from huggingface_hub import snapshot_download as d; import json; assert json.load(open(d("acme/my-model")+"/onnx/config.json"))["model_type"]=="acme"'
  HF_ENDPOINT=$BASE/repository/hf-proxy venv/bin/python -c 'from huggingface_hub import snapshot_download as d; import os; assert os.path.getsize(d("hf-internal-testing/tiny-random-bert")+"/model.safetensors") > 100000'
  HF_ENDPOINT=$BASE/repository/hf-proxy venv/bin/python -c 'from huggingface_hub import hf_hub_download as d; import json; json.load(open(d("hf-internal-testing/tiny-random-bert","config.json")))'
}

check_alpine() {
  repo '{"name":"alpine-hosted","format":"alpine","type":"hosted","private":true}'
  repo '{"name":"alpine-proxy","format":"alpine","type":"proxy","remoteUrl":"https://dl-cdn.alpinelinux.org/alpine","private":true}'
  in_container alpine:3.20 sh -euc 'echo "$AUTH/alpine-proxy/v3.20/main" >/etc/apk/repositories && apk add tree && apk fetch tree && cp tree-*.apk pkg.apk && chmod 666 pkg.apk'
  upload pkg.apk "alpine-hosted/v3.20/main/x86_64/$(basename "$(ls tree-*.apk)")"
  in_container alpine:3.20 sh -euc 'echo "$AUTH/alpine-hosted/v3.20/main" >/etc/apk/repositories && apk add --allow-untrusted tree && tree --version'
}

check_webhook() { # a signed delivery that a receiver can verify
  cat >recv.py <<'X'
import hashlib, hmac, http.server
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        b = self.rfile.read(int(self.headers["Content-Length"]))
        ok = self.headers["X-RepoMan-Signature"] == "sha256=" + hmac.new(b"hook-secret", b, hashlib.sha256).hexdigest()
        open("got", "a").write(f"{ok} {b.decode()}\n"); self.send_response(204); self.end_headers()
http.server.HTTPServer(("127.0.0.1", 18099), H).serve_forever()
X
  python3 recv.py & local pid=$!; sleep 1
  api POST /webhooks '{"name":"hook","url":"http://127.0.0.1:18099/","secret":"hook-secret","events":["repository.*"],"enabled":true}'
  repo '{"name":"hooked","format":"raw","type":"hosted"}'
  for _ in $(seq 30); do grep -q 'True.*repository.create.*hooked' got 2>/dev/null && break; sleep 0.5; done
  kill $pid; cat got; grep -q 'True.*repository.create.*hooked' got
}

check_gotify() {
  docker run -d --name rm-gotify -p 127.0.0.1:18090:80 -e GOTIFY_DEFAULTUSER_PASS=admin gotify/server
  for _ in $(seq 60); do curl -sf http://127.0.0.1:18090/health && break; sleep 0.5; done
  local app id; app=$(curl -sSf -u admin:admin -H 'Content-Type: application/json' -d '{"name":"RepoMan"}' http://127.0.0.1:18090/application | jq -r .token)
  id=$(api POST /notifiers "{\"name\":\"phone\",\"kind\":\"gotify\",\"url\":\"http://127.0.0.1:18090\",\"token\":\"$app\",\"priority\":4,\"alertPriority\":8,\"enabled\":true}" | jq -r .id)
  api POST "/notifiers/$id/test"
  for _ in $(seq 30); do curl -sSf -u admin:admin http://127.0.0.1:18090/message >messages; jq -e '.messages|length>0' messages && break; sleep 0.5; done
  jq -c '.messages[]|{title,message,priority}' messages; jq -e '.messages|length>0' messages
}

check_sso() { # a complete sign-in with a real OpenID Connect provider (Dex)
  cat >dex.yaml <<X
issuer: http://localhost:5556/dex
storage: {type: memory}
web: {http: 0.0.0.0:5556}
oauth2: {skipApprovalScreen: true}
staticClients: [{id: repoman, secret: dex-secret, name: RepoMan, redirectURIs: ["$BASE/api/auth/oidc/callback"]}]
enablePasswordDB: true
staticPasswords: [{email: erin@example.com, username: erin, userID: "42", hash: "$(python3 -c 'import crypt;print(crypt.crypt("erin-pass",crypt.mksalt(crypt.METHOD_BLOWFISH,rounds=1024)))' 2>/dev/null || htpasswd -bnBC 10 "" erin-pass | tr -d ':\n' | sed 's/^\$2y/$2a/')"}]
X
  docker run -d --name rm-dex --network host -v "$PWD/dex.yaml:/dex.yaml:ro" ghcr.io/dexidp/dex:v2.41.1 dex serve /dex.yaml
  for _ in $(seq 60); do curl -sf http://localhost:5556/dex/healthz && break; sleep 0.5; done
  api PUT /settings/oidc '{"enabled":true,"autoCreate":true,"issuer":"http://localhost:5556/dex","clientId":"repoman","clientSecret":"dex-secret","scopes":"openid profile email","buttonLabel":"Dex","usernameClaim":"name","defaultRole":"viewer"}'
  local form; form=$(curl -sS -L -c jar -b jar -o login.html -w '%{url_effective}' "$BASE/api/auth/oidc/login")
  case "$form" in *5556/dex/auth*) ;; *) echo "no redirect to the provider: $form"; return 1 ;; esac
  curl -sS -L -c jar -b jar -o after.html -w '%{url_effective}\n' --data-urlencode login=erin@example.com --data-urlencode password=erin-pass "$form"
  curl -sS --fail-with-body -b jar "$BASE/api/auth/me" | tee me; jq -e '.username=="erin" and .role=="viewer"' me
}

ALL="maven npm pypi docker helm go apt yum conda cargo dart huggingface alpine webhook gotify sso"
CHECKS=${*:-$ALL}
declare -A PIDS
for c in $CHECKS; do
  mkdir "$WORK/$c"
  (cd "$WORK/$c" && set -exo pipefail && "check_$c") >"$WORK/$c.log" 2>&1 & PIDS[$c]=$!
done
failed=
for c in $CHECKS; do
  if wait "${PIDS[$c]}"; then echo "PASS $c"; else echo "FAIL $c"; failed="$failed $c"; fi
done
for c in $failed; do echo "::group::$c"; sed "s/$TOKEN/<token>/g" "$WORK/$c.log" | tail -60; echo "::endgroup::"; done
if [ -n "$failed" ]; then echo "::group::server log (errors)"; grep -vE ' (200|201|202|204|206|304|307) ' "$WORK/server.log" | tail -80; echo "::endgroup::"; echo "failed:$failed"; exit 1; fi
