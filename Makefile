.PHONY: test android

test:
	build/libgit2.sh linux-amd64
	PKG_CONFIG_LIBDIR="$(CURDIR)/build/cache/prefix-linux-amd64/lib/pkgconfig" go test -race ./internal/...

build/cache/android-debug.p12:
	mkdir -p build/cache
	keytool -genkeypair -storetype PKCS12 -keystore $@ -storepass android -alias android -keyalg RSA -keysize 2048 -validity 10000 -dname 'CN=muh-disk development'

android: build/cache/android-debug.p12
	build/libgit2.sh android-arm64
	mkdir -p build/out
	PKG_CONFIG_LIBDIR="$(CURDIR)/build/cache/prefix-android-arm64/lib/pkgconfig" gogio -signkey build/cache/android-debug.p12 -signpass android -target android -arch arm64 -minsdk 30 -targetsdk 35 -appid dev.uberdever.muhdisk.v03 -name muh-disk -version 0.3.0.1 -o build/out/muh-disk.apk ./cmd/android
