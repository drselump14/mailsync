defmodule MailsyncImap.PartsTest do
  use ExUnit.Case, async: true

  alias MailsyncImap.{Daemon, Go, Wake}

  @moduletag :tmp_dir

  test "a sleep is wall time without monotonic time" do
    assert Wake.slept({0, 0}, {2_000, 2_000}) == 0
    assert Wake.slept({0, 0}, {602_000, 2_000}) == 600_000
    # A clock set back is no sleep.
    assert Wake.slept({600_000, 0}, {0, 2_000}) == 0
  end

  test "accounts and credentials from the mailsync binary", %{tmp_dir: dir} do
    bin =
      script(dir, """
      case "$*" in
        "imapd accounts") echo '{"socket":"/s","imapd_socket":"/i","accounts":[{"name":"a","host":"h","port":993,"tls":"implicit","idle":["INBOX"]}]}' ;;
        "imapd credential a") echo '{"auth":"xoauth2","user":"u","secret":"old"}' ;;
        "imapd credential a --renew") echo '{"error":"invalid_grant","needs_auth":true}' ;;
        "imapd credential b") echo '{"error":"offline"}' ;;
        *) echo secret; exit 3 ;;
      esac
      """)

    assert {:ok,
            %{
              socket: "/s",
              imapd_socket: "/i",
              accounts: [%{name: "a", tls: true, idle: ["INBOX"]}]
            }} =
             Go.accounts(bin)

    assert {:ok, %{auth: :xoauth2, user: "u", secret: "old"}} = Go.credential(bin, "a", false)
    assert {:error, {:needs_auth, _}} = Go.credential(bin, "a", true)
    assert {:error, {:credential, "offline"}} = Go.credential(bin, "b", false)
    assert {:error, {:mailsync_exit, 3}} = Go.credential(bin, "c", false)
    assert {:error, {:mailsync_not_run, :enoent}} = Go.credential(bin <> "x", "a", false)
  end

  test "sync request over the control socket" do
    # A short path: unix socket paths are limited to about 100 bytes.
    path = Path.join(System.tmp_dir!(), "ms#{System.unique_integer([:positive])}.sock")
    on_exit(fn -> File.rm(path) end)

    {:ok, listener} =
      :gen_tcp.listen(0, [:binary, active: false, packet: :line, ip: {:local, path}])

    server =
      Task.async(fn ->
        for reply <- [~s({"ok":true}\n), ~s({"ok":false,"error":"queue full"}\n)] do
          {:ok, conn} = :gen_tcp.accept(listener)
          {:ok, line} = :gen_tcp.recv(conn, 0)
          :ok = :gen_tcp.send(conn, reply)
          JSON.decode!(line)
        end
      end)

    assert :ok = Daemon.sync(path, "a/INBOX")
    assert {:error, "queue full"} = Daemon.sync(path, "a/INBOX")
    assert [%{"cmd" => "sync", "target" => "a/INBOX"}, _] = Task.await(server)
    assert {:error, :enoent} = Daemon.sync(path <> "x", "a/INBOX")
  end

  defp script(dir, body) do
    path = Path.join(dir, "mailsync")
    File.write!(path, "#!/bin/sh\n" <> body)
    File.chmod!(path, 0o755)
    path
  end
end
