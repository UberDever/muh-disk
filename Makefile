.PHONY: test linux termux android-bind android

test:
	go test ./...

linux:
	mkdir -p build
	CGO_ENABLED=0 go build -trimpath -o build/muh-disk ./cmd/muh-disk

# Termux uses Android's linker and libc. Build a native PIE for each APK ABI.
termux:
	mkdir -p build/termux-arm64 build/termux-x86_64
	CC="$(ANDROID_NDK_HOME)/toolchains/llvm/prebuilt/linux-x86_64/bin/aarch64-linux-android26-clang" GOOS=android GOARCH=arm64 CGO_ENABLED=1 go build -trimpath -ldflags='-extldflags=-Wl,-z,max-page-size=16384' -o build/termux-arm64/muh-disk ./cmd/muh-disk
	CC="$(ANDROID_NDK_HOME)/toolchains/llvm/prebuilt/linux-x86_64/bin/x86_64-linux-android26-clang" GOOS=android GOARCH=amd64 CGO_ENABLED=1 go build -trimpath -ldflags='-extldflags=-Wl,-z,max-page-size=16384' -o build/termux-x86_64/muh-disk ./cmd/muh-disk

android-bind:
	mkdir -p build/tools
	GOBIN="$(CURDIR)/build/tools" go install golang.org/x/mobile/cmd/gobind golang.org/x/mobile/cmd/gomobile
	GOFLAGS="-buildvcs=false" PATH="$(CURDIR)/build/tools:$$PATH" build/tools/gomobile bind -target=android/arm64,android/amd64 -androidapi=26 -ldflags='-extldflags=-Wl,-z,max-page-size=16384' -o build/mobile.aar ./mobile

android:
	cd android && ./gradlew :app:assembleDebug
