defmodule MailsyncImap.ApplicationTest do
  # Not async: the children have fixed names.
  use ExUnit.Case

  alias MailsyncImap.Application, as: App

  @moduletag :tmp_dir

  test "nothing is watched without account names" do
    assert App.children(%{}) == []
  end

  test "the IDLE restart time can be set", %{tmp_dir: dir} do
    env = %{"MAILSYNC_IMAP_ACCOUNTS" => "a", "MAILSYNC_BIN" => fake_mailsync(dir)}
    assert idle_restart(env) == nil
    assert env |> Map.put("MAILSYNC_IMAP_IDLE_MINUTES", "28") |> idle_restart() == 28 * 60_000
  end

  test "auto takes the accounts that are set to elixir", %{tmp_dir: dir} do
    watched = fn account ->
      env = %{"MAILSYNC_IMAP_ACCOUNTS" => "auto", "MAILSYNC_BIN" => fake_mailsync(dir, account)}
      has?(env, MailsyncImap.Watcher)
    end

    assert watched.(~s("backend":"elixir",))
    refute watched.(~s("backend":"go",))
  end

  test "commands that change mail are off unless asked for", %{tmp_dir: dir} do
    env = %{"MAILSYNC_IMAP_ACCOUNTS" => "a", "MAILSYNC_BIN" => fake_mailsync(dir)}
    refute has?(env, MailsyncImap.Api)
    refute has?(env, MailsyncImap.Session)
    assert env |> Map.put("MAILSYNC_IMAP_API", "on") |> has?(MailsyncImap.Api)

    api = Map.put(env, "MAILSYNC_IMAP_API", "on")
    refute writes?(api)
    assert api |> Map.put("MAILSYNC_IMAP_WRITES", "on") |> writes?()

    polling = Map.put(env, "MAILSYNC_IMAP_POLL_SECONDS", "10")
    assert has?(polling, MailsyncImap.Session) and has?(polling, MailsyncImap.Poller)
    refute has?(polling, MailsyncImap.Api)
  end

  test "the tree boots and writes to the event log", %{tmp_dir: dir} do
    bin = fake_mailsync(dir)
    log = Path.join(dir, "watch.log")

    env = %{"MAILSYNC_IMAP_ACCOUNTS" => "a", "MAILSYNC_BIN" => bin, "MAILSYNC_IMAP_LOG" => log}
    opts = [strategy: :one_for_one]
    start_supervised!(%{id: :app, start: {Supervisor, :start_link, [App.children(env), opts]}})

    assert %{"event" => "lost", "account" => "a", "reason" => "econnrefused"} =
             first_line(log, 100)
  end

  defp has?(env, module), do: env |> App.children() |> Enum.any?(&match?({^module, _}, &1))

  defp writes?(env) do
    {_api, opts} = env |> App.children() |> List.keyfind(MailsyncImap.Api, 0)
    opts[:writes]
  end

  defp idle_restart(env) do
    {MailsyncImap.Watcher, opts} = env |> App.children() |> List.last()
    opts[:client_opts][:idle_restart]
  end

  defp fake_mailsync(dir, more \\ "") do
    bin = Path.join(dir, "mailsync")
    # Port 1 on this computer: nothing listens there.
    account = ~s({#{more}"name":"a","host":"127.0.0.1","port":1,"tls":"none","idle":["INBOX"]})

    File.write!(
      bin,
      ~s(#!/bin/sh\necho '{"socket":"/s","imapd_socket":"/i","accounts":[#{account}]}'\n)
    )

    File.chmod!(bin, 0o755)
    bin
  end

  defp first_line(path, tries) when tries > 0 do
    case File.read(path) do
      {:ok, text} when text != "" ->
        text |> String.split("\n") |> hd() |> JSON.decode!()

      _not_yet ->
        Process.sleep(20)
        first_line(path, tries - 1)
    end
  end
end
