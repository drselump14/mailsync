defmodule MailsyncImap.SessionTest do
  # Not async: the sessions share the Wake registry.
  use ExUnit.Case

  alias ExImap.ListData
  alias MailsyncImap.{Account, Api, MailServer, Session, Wake}

  setup do
    start_supervised!(Wake.registry())
    mem = MailServer.start([{"INBOX", []}, {"Spam", []}, {"Bin", []}])
    port = MailServer.serve(mem)
    for subject <- ["one", "two", "three"], do: MailServer.append(port, subject)
    {:ok, mem: mem, port: port}
  end

  test "moves spam over one connection", %{port: port} do
    session = session(port)
    assert {:ok, "Spam"} = Session.move_to_spam(session, move(1))
    client = :sys.get_state(session).client
    assert {:ok, "Bin"} = Session.move_to_spam(session, move(2, folder: "Bin"))

    assert :sys.get_state(session).client == client
    assert for(name <- ["INBOX", "Spam", "Bin"], do: MailServer.count(port, name)) == [1, 1, 1]
  end

  test "a renumbered INBOX moves nothing", %{port: port} do
    session = session(port)
    assert {:ok, _} = Session.move_to_spam(session, move(1))
    known = :sys.get_state(session).selected.uid_validity

    assert {:error, :uid_validity_changed} =
             Session.move_to_spam(session, move(2, uid_validity: known + 1))

    assert MailServer.count(port, "INBOX") == 2
    assert {:ok, _} = Session.move_to_spam(session, move(2, uid_validity: known))
  end

  test "a refused move keeps the connection", %{port: port} do
    session = session(port)
    assert :ok = Session.check(session)
    client = :sys.get_state(session).client

    assert {:error, %ExImap.Error{type: :no}} =
             Session.move_to_spam(session, move(1, folder: "Nowhere"))

    assert :sys.get_state(session).client == client
    assert MailServer.count(port, "INBOX") == 3
  end

  test "connects again after the server went away", %{mem: mem, port: port} do
    session = session(port)
    assert :ok = Session.check(session)
    stop_supervised!(:server)
    assert_receive {:log, %{event: :session_lost}}, 2_000
    assert {:error, :econnrefused} = Session.check(session)

    MailServer.serve(mem, port)
    assert {:ok, "Spam"} = Session.move_to_spam(session, move(1))
  end

  test "a connection that does not answer is replaced before the command", %{port: port} do
    session = session(port, check_after: 0)
    assert :ok = Session.check(session)
    client = :sys.get_state(session).client
    ref = Process.monitor(client)
    :sys.suspend(client)

    assert {:ok, "Spam"} = Session.move_to_spam(session, move(1))
    assert_receive {:DOWN, ^ref, :process, ^client, :killed}
    assert MailServer.count(port, "Spam") == 1
  end

  test "a command whose caller gave up is not run", %{port: port} do
    session = session(port)
    assert {:error, :timeout} = Session.move_to_spam(session, move(1), 0)
    assert MailServer.count(port, "INBOX") == 3
  end

  test "a wake-up replaces the connection", %{port: port} do
    session(port)
    assert_receive {:log, %{event: :session_ready}}, 2_000
    Wake.publish(60_000)
    assert_receive {:log, %{event: :session_ready}}, 2_000
  end

  test "finds the spam folder by its mark, then by its name" do
    named = %ListData{mailbox: "INBOX.spam"}
    marked = %ListData{mailbox: "Werbung", attrs: ["\\HasNoChildren", "\\Junk"]}
    assert {:ok, "Werbung"} = Session.find_junk([named, marked], false)
    assert {:ok, "INBOX.spam"} = Session.find_junk([%ListData{mailbox: "INBOX"}, named], false)
    assert {:error, :no_spam_folder} = Session.find_junk([%ListData{mailbox: "INBOX"}], false)

    # A Gmail label named Spam is not the spam folder.
    assert {:ok, "Werbung"} = Session.find_junk([named, marked], true)
    assert {:error, :gmail_spam_hidden} = Session.find_junk([named], true)
  end

  describe "the socket" do
    setup %{port: port} do
      path = Path.join(System.tmp_dir!(), "ms#{System.unique_integer([:positive])}.sock")
      on_exit(fn -> File.rm(path) end)
      # Left over from a service that was killed.
      {:ok, old} = :gen_tcp.listen(0, ip: {:local, path})
      :gen_tcp.close(old)
      start_supervised!({Api, path: path, writes: true, sessions: %{"acct" => sessions(port)}})
      {:ok, path: path}
    end

    test "answers one request per connection", %{path: path, port: port} do
      assert %{"ok" => true} = ask(path, ~s({"cmd":"check","account":"acct"}))

      spam = ~s({"cmd":"spam","account":"acct","uid":1,"uid_validity":0,"folder":""})
      assert %{"ok" => true, "folder" => "Spam"} = ask(path, spam)
      assert MailServer.count(port, "Spam") == 1
    end

    test "refuses bad requests", %{path: path, port: port} do
      for {line, kind} <- [
            {"nonsense", "bad_request"},
            {~s({"cmd":"check","account":"other"}), "unknown_account"},
            {~s({"cmd":"spam","account":"acct","uid":0}), "bad_request"},
            {~s({"cmd":"spam","account":"acct","uid":"1:*"}), "bad_request"},
            {~s({"cmd":"delete","account":"acct"}), "bad_request"},
            {~s|{"cmd":"flags","account":"acct","folder":"INBOX","uid_validity":0,"set":"1) LOGOUT"}|,
             "bad_request"}
          ] do
        assert %{"ok" => false, "kind" => ^kind, "error" => _} = ask(path, line)
      end

      assert MailServer.count(port, "INBOX") == 3
    end

    test "reads a folder for a sync and leaves the mails unread", %{path: path} do
      select = ~s({"cmd":"select","account":"acct","folder":"INBOX"})
      assert %{"messages" => 3, "uid_validity" => validity} = ask(path, select)

      read = fn cmd, validity ->
        ~s({"cmd":"#{cmd}","account":"acct","folder":"INBOX","uid_validity":#{validity},"set":"1:2"})
      end

      assert %{"uids" => [1, 2, 3]} = ask(path, read.("uids", validity))

      for _again <- 1..2 do
        assert %{"messages" => [%{"uid" => 1, "flags" => []}, %{"uid" => 2}]} =
                 ask(path, read.("flags", validity))

        reply = ask_raw(path, read.("fetch", validity))
        assert [head, rest] = String.split(reply, "\n", parts: 2)
        assert %{"message" => %{"uid" => 1, "size" => size, "date" => _}} = JSON.decode!(head)
        assert "Subject: one\r\n\r\nhello\r\n" = binary_part(rest, 0, size)
        assert String.ends_with?(reply, ~s({"ok":true}\n))
      end

      assert %{"kind" => "uid_validity_changed"} = ask(path, read.("uids", validity + 1))
    end

    test "only the user can open it, and only one service", %{path: path} do
      assert Bitwise.band(File.stat!(path).mode, 0o777) == 0o600
      Process.flag(:trap_exit, true)
      assert {:error, :already_running} = Api.start_link(path: path, sessions: %{})
    end
  end

  test "a service without writes changes nothing", %{port: port} do
    path = Path.join(System.tmp_dir!(), "ms#{System.unique_integer([:positive])}.sock")
    start_supervised!({Api, path: path, sessions: %{"acct" => sessions(port)}})
    target = ~s("account":"acct","folder":"INBOX","uid_validity":0,"set":"1","uid":1)

    for cmd <- ~w(store move delete spam) do
      request = ~s({"cmd":"#{cmd}",#{target},"to":"Bin","add":["\\\\Seen"]})
      assert %{"kind" => "read_only"} = ask(path, request)
    end

    append = ~s({"cmd":"append",#{target},"size":6}\nhello)
    assert %{"kind" => "read_only"} = ask(path, append)
    assert for(name <- ["INBOX", "Spam", "Bin"], do: MailServer.count(port, name)) == [3, 0, 0]
  end

  test "mails are read in portions" do
    assert Api.portions([{1, 5}, {2, 5}, {3, 1}, {4, 99}, {5, 1}], 10) == [[1, 2], [3], [4], [5]]
    assert Api.portions([]) == []
  end

  defp ask(path, line), do: path |> ask_raw(line) |> JSON.decode!()

  defp ask_raw(path, line) do
    {:ok, conn} = :gen_tcp.connect({:local, path}, 0, [:binary, active: false])
    :ok = :gen_tcp.send(conn, line <> "\n")
    receive_all(conn, "")
  end

  defp receive_all(conn, read) do
    case :gen_tcp.recv(conn, 0, 5_000) do
      {:ok, more} -> receive_all(conn, read <> more)
      {:error, :closed} -> read
    end
  end

  defp sessions(port),
    do: %{commands: session(port), sync: session(port, name: :sync_session, lazy: true)}

  defp move(uid, opts \\ []),
    do: Map.merge(%{uid: uid, uid_validity: 0, folder: nil}, Map.new(opts))

  defp session(port, opts \\ []) do
    test = self()
    account = %Account{name: "acct", host: "127.0.0.1", port: port, tls: false}

    [
      account: account,
      credential: fn _renew? -> {:ok, MailServer.password()} end,
      log: &send(test, {:log, &1})
    ]
    |> Keyword.merge(opts)
    |> then(&start_supervised!({Session, &1}))
  end
end
