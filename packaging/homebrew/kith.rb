# Reference Homebrew formula for connorhriley/homebrew-tap (Formula/kith.rb).
# Update version and sha256 values from SHA256SUMS.txt on each GitHub Release.
class Kith < Formula
  desc "Local coordination daemon and CLI for parallel coding agents"
  homepage "https://github.com/connorhriley/kith"
  version "0.6.0"
  license "MIT"
  tag = "v#{version}" # Resources have no version of their own, so they can't use it directly.

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/connorhriley/kith/releases/download/#{tag}/kith-darwin-arm64", using: :nounzip
      sha256 "REPLACE_WITH_DARWIN_ARM64_SHA256"
      resource "fleet" do
        url "https://github.com/connorhriley/kith/releases/download/#{tag}/kith-fleet-darwin-arm64", using: :nounzip
        sha256 "REPLACE_WITH_FLEET_DARWIN_ARM64_SHA256"
      end
    else
      url "https://github.com/connorhriley/kith/releases/download/#{tag}/kith-darwin-amd64", using: :nounzip
      sha256 "REPLACE_WITH_DARWIN_AMD64_SHA256"
      resource "fleet" do
        url "https://github.com/connorhriley/kith/releases/download/#{tag}/kith-fleet-darwin-amd64", using: :nounzip
        sha256 "REPLACE_WITH_FLEET_DARWIN_AMD64_SHA256"
      end
    end

    resource "menubar" do
      url "https://github.com/connorhriley/kith/releases/download/#{tag}/kith-menubar", using: :nounzip
      sha256 "REPLACE_WITH_MENUBAR_SHA256"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/connorhriley/kith/releases/download/#{tag}/kith-linux-arm64", using: :nounzip
      sha256 "REPLACE_WITH_LINUX_ARM64_SHA256"
      resource "fleet" do
        url "https://github.com/connorhriley/kith/releases/download/#{tag}/kith-fleet-linux-arm64", using: :nounzip
        sha256 "REPLACE_WITH_FLEET_LINUX_ARM64_SHA256"
      end
    else
      url "https://github.com/connorhriley/kith/releases/download/#{tag}/kith-linux-amd64", using: :nounzip
      sha256 "REPLACE_WITH_LINUX_AMD64_SHA256"
      resource "fleet" do
        url "https://github.com/connorhriley/kith/releases/download/#{tag}/kith-fleet-linux-amd64", using: :nounzip
        sha256 "REPLACE_WITH_FLEET_LINUX_AMD64_SHA256"
      end
    end
  end

  def install
    binary = Dir["kith-*"].first || "kith"
    bin.install binary => "kith"
    resource("fleet").stage do
      fleet_bin = Dir["kith-fleet-*"].first || "kith-fleet"
      bin.install fleet_bin => "kith-fleet"
    end
    if OS.mac?
      resource("menubar").stage do
        bin.install "kith-menubar"
      end
    end
  end

  def caveats
    <<~EOS
      Run `kith install` to wire up detected MCP clients, hooks, the local daemon, and the macOS menu bar app.
      Run `kith fleet` to see every coding agent on your machine.
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/kith version")
  end
end
