.PHONY: test android linux

test:
	build/libgit2.sh linux-amd64
	PKG_CONFIG_LIBDIR="$(CURDIR)/build/cache/prefix-linux-amd64/lib/pkgconfig" go test -race ./internal/... ./cmd/...

build/cache/android-debug.p12:
	mkdir -p build/cache
	keytool -genkeypair -storetype PKCS12 -keystore $@ -storepass android -alias android -keyalg RSA -keysize 2048 -validity 10000 -dname 'CN=muh-disk development'

android: build/cache/android-debug.p12
	build/libgit2.sh android-arm64
	mkdir -p build/out
	PKG_CONFIG_LIBDIR="$(CURDIR)/build/cache/prefix-android-arm64/lib/pkgconfig" build/android.sh

linux:
	build/libgit2.sh linux-amd64
	mkdir -p build/out
	PKG_CONFIG_LIBDIR="$(CURDIR)/build/cache/prefix-linux-amd64/lib/pkgconfig" go build -ldflags "-X main.versionName=$$(cat VERSION)" -o build/out/muh-disk ./cmd/muh-disk
