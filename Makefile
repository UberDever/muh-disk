.PHONY: test linux android-bind android

test:
	go test ./...

linux:
	mkdir -p build
	CGO_ENABLED=0 go build -trimpath -o build/muh-disk ./cmd/muh-disk

android-bind:
	mkdir -p build/tools
	GOBIN="$(CURDIR)/build/tools" go install golang.org/x/mobile/cmd/gobind golang.org/x/mobile/cmd/gomobile
	GOFLAGS="-buildvcs=false" PATH="$(CURDIR)/build/tools:$$PATH" build/tools/gomobile bind -target=android/arm64,android/amd64 -androidapi=26 -ldflags='-extldflags=-Wl,-z,max-page-size=16384' -o build/mobile.aar ./mobile

android:
	cd android && ./gradlew :app:assembleDebug
