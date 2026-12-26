defmodule MailsyncImap.WatcherTest do
  # Not async: the watchers share the Wake registry.
  use ExUnit.Case

  alias ExImap.{Client, MemServer, Server}
  alias MailsyncImap.{Account, Wake, Watcher}

  setup do
    start_supervised!(Wake.registry())
    mem = start_supervised!(MemServer)
    user = start_supervised!(%{id: :user, start: {MemServer.User, :start_link, ["u", "pass"]}})
    :ok = MemServer.User.create(user, "INBOX")
    :ok = MemServer.add_user(mem, user)
    {:ok, mem: mem, port: serve(mem, 0)}
  end

  test "reports once when IDLE starts, then on every change", %{port: port} do
    watch(port)
    assert_receive {:log, %{event: :ready, account: "acct", folder: "INBOX"}}, 2_000
    assert_receive :sync

    append(port)
    assert_receive {:log, %{event: :changed, events: [:exists | _]}}, 2_000
    assert_receive :sync
  end

  test "mail that arrived while disconnected is reported on reconnect", %{mem: mem, port: port} do
    watch(port)
    assert_receive {:log, %{event: :ready}}, 2_000
    assert_receive :sync

    stop_supervised!(:server)
    assert_receive {:log, %{event: :lost}}, 2_000
    refute_received :sync

    serve(mem, port)
    append(port)
    assert_receive {:log, %{event: :ready}}, 2_000
    assert_receive :sync
  end

  test "waits longer after each failure" do
    {:ok, socket} = :gen_tcp.listen(0, ip: {127, 0, 0, 1})
    {:ok, port} = :inet.port(socket)
    :gen_tcp.close(socket)
    watch(port, backoff: {10, 40})

    for wait <- [10, 20, 40, 40] do
      assert_receive {:log, %{event: :lost, reason: :econnrefused, retry_ms: ^wait}}, 1_000
    end
  end

  test "a wake-up replaces the connection and reports", %{port: port} do
    pid = watch(port)
    assert_receive :sync, 2_000
    old = :sys.get_state(pid).client
    ref = Process.monitor(old)

    Wake.publish(60_000)
    assert_receive {:DOWN, ^ref, :process, ^old, :killed}, 1_000
    assert_receive {:log, %{event: :ready}}, 2_000
    assert_receive :sync, 2_000
    refute :sys.get_state(pid).client == old
  end

  test "a wake-up ends a long wait", %{port: port} do
    test = self()

    credential = fn _renew? ->
      send(test, :asked)

      receive do
        {:credential, reply} -> reply
      end
    end

    pid = watch(port, credential: credential)
    assert_receive :asked, 2_000
    send(pid, {:credential, {:error, {:needs_auth, "sign in"}}})
    assert_receive {:log, %{event: :lost, reason: :needs_auth, retry_ms: 300_000}}, 1_000

    Wake.publish(60_000)
    assert_receive :asked, 1_000
    send(pid, {:credential, {:ok, password()}})
    assert_receive :sync, 2_000
  end

  test "a refused password waits for the user and is not logged", %{port: port} do
    watch(port, credential: fn _renew? -> {:ok, %{password() | secret: "wrong"}} end)
    assert_receive {:log, %{event: :lost, reason: :needs_auth} = event}, 2_000
    refute inspect(event) =~ "wrong"
  end

  test "a failed sync request is logged and the watcher goes on", %{port: port} do
    pid = watch(port, on_change: fn -> {:error, :enoent} end)
    assert_receive {:log, %{event: :sync_request_failed, reason: :enoent}}, 2_000
    append(port)
    assert_receive {:log, %{event: :changed}}, 2_000
    assert is_pid(:sys.get_state(pid).client)
  end

  defp password, do: %{auth: :password, user: "u", secret: "pass"}

  defp serve(mem, port) do
    opts = [
      port: port,
      caps: ["IMAP4rev1", "IDLE"],
      insecure_auth: true,
      new_session: fn _conn -> {:ok, MemServer.new_session(mem)} end
    ]

    pid = start_supervised!(%{id: :server, start: {Server, :start_link, [opts]}})
    Server.port(pid)
  end

  defp watch(port, opts \\ []) do
    test = self()
    account = %Account{name: "acct", host: "127.0.0.1", port: port, tls: false}

    [
      account: account,
      folder: "INBOX",
      credential: fn _renew? -> {:ok, password()} end,
      on_change: fn -> send(test, :sync) && :ok end,
      log: &send(test, {:log, &1}),
      backoff: {20, 200}
    ]
    |> Keyword.merge(opts)
    |> then(&start_supervised!({Watcher, &1}))
  end

  defp append(port) do
    {:ok, client} = Client.start_link(host: "127.0.0.1", port: port)
    :ok = Client.login(client, "u", "pass")
    {:ok, _} = Client.append(client, "INBOX", "Subject: hi\r\n\r\nhello\r\n")
    :ok = Client.logout(client)
  end
end
