class AgentMcpGo < Formula
  desc "Remote agent workspace over MCP"
  homepage "https://github.com/bsbofmusic/agent-mcp-go"
  url "https://github.com/bsbofmusic/agent-mcp-go.git", tag: "v4.4.3"
  license :cannot_represent # MITNC-1.0 (see LICENSE)

  depends_on "go" => :build
  depends_on "git"
  depends_on "ripgrep"

  def install
    ENV["CGO_ENABLED"] = "0"
    system "go", "build", "-buildvcs=false", *std_go_args, "."
    pkgshare.install "config.example.json"
  end

  test do
    assert_equal "agent-mcp-go #{version}", shell_output("#{bin}/agent-mcp-go --version").strip
  end
end
