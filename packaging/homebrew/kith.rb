# Reference Homebrew formula for connorhriley/homebrew-tap (Formula/kith.rb).
# Update version and sha256 values from SHA256SUMS.txt on each GitHub Release.
class Kith < Formula
  desc "Local coordination daemon and CLI for parallel coding agents"
  homepage "https://github.com/connorhriley/kith"
  version "0.5.3"
  license "MIT"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/connorhriley/kith/releases/download/v#{version}/kith-darwin-arm64"
      sha256 "REPLACE_WITH_DARWIN_ARM64_SHA256"
    else
      url "https://github.com/connorhriley/kith/releases/download/v#{version}/kith-darwin-amd64"
      sha256 "REPLACE_WITH_DARWIN_AMD64_SHA256"
    end

    resource "menubar" do
      url "https://github.com/connorhriley/kith/releases/download/v#{version}/kith-menubar"
      sha256 "REPLACE_WITH_MENUBAR_SHA256"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/connorhriley/kith/releases/download/v#{version}/kith-linux-arm64"
      sha256 "REPLACE_WITH_LINUX_ARM64_SHA256"
    else
      url "https://github.com/connorhriley/kith/releases/download/v#{version}/kith-linux-amd64"
      sha256 "REPLACE_WITH_LINUX_AMD64_SHA256"
    end
  end

  def install
    binary = Dir["kith-*"].first || "kith"
    bin.install binary => "kith"
    if OS.mac?
      resource("menubar").stage do
        bin.install "kith-menubar"
      end
    end
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/kith version")
  end
end
