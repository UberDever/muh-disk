.PHONY: test android linux

test:
	build/libgit2.sh linux-amd64
	PKG_CONFIG_LIBDIR="$(CURDIR)/build/cache/prefix-linux-amd64/lib/pkgconfig" go test -race ./docs ./internal/... ./cmd/...

build/cache/android-debug.p12:
	mkdir -p build/cache
	keytool -genkeypair -storetype PKCS12 -keystore $@ -storepass android -alias android -keyalg RSA -keysize 2048 -validity 10000 -dname 'CN=muh-disk development'

android: build/cache/android-debug.p12
	build/libgit2.sh android-arm64
	go run ./build/notices android
	mkdir -p build/out
	PKG_CONFIG_LIBDIR="$(CURDIR)/build/cache/prefix-android-arm64/lib/pkgconfig" build/android.sh

# Keep musl objects separate from the native library used by the race detector.
linux:
	build/libgit2.sh linux-amd64-musl
	mkdir -p build/out
	CC=musl-gcc CGO_ENABLED=1 PKG_CONFIG_LIBDIR="$(CURDIR)/build/cache/prefix-linux-amd64-musl/lib/pkgconfig" \
		go build -tags netgo,osusergo -ldflags "-linkmode external -extldflags -static -X main.versionName=$$(cat VERSION)" -o build/out/muh-disk ./cmd/muh-disk
	readelf -lW build/out/muh-disk > build/out/linux-headers.txt
	! grep -E 'INTERP|DYNAMIC' build/out/linux-headers.txt
	test "$$(build/out/muh-disk --version)" = "muh-disk $$(cat VERSION)"
	go run ./build/notices linux
	tar -czf build/out/muh-disk-linux-amd64.tar.gz -C "$(CURDIR)/build/out" muh-disk go-notices.txt -C "$(CURDIR)" LICENSE \
		-C "$(CURDIR)/build/cache/prefix-linux-amd64-musl" libgit2-notices.txt -C "$(CURDIR)/build" musl-notices.txt
