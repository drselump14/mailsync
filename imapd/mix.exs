defmodule MailsyncImap.MixProject do
  use Mix.Project

  def project do
    [
      app: :mailsync_imap,
      version: "0.1.0",
      elixir: "~> 1.18",
      start_permanent: Mix.env() == :prod,
      elixirc_paths: if(Mix.env() == :test, do: ["lib", "test/support"], else: ["lib"]),
      deps: [{:ex_imap, path: "../../ex_imap"}]
    ]
  end

  def application do
    [extra_applications: [:logger], mod: {MailsyncImap.Application, []}]
  end
end
