defmodule MailsyncImap.PollerTest do
  # Not async: the sessions share the Wake registry.
  use ExUnit.Case

  alias MailsyncImap.{Account, MailServer, Poller, Session, Wake}

  setup do
    start_supervised!(Wake.registry())
    port = [{"INBOX", []}, {"Spam", []}] |> MailServer.start() |> MailServer.serve()
    account = %Account{name: "acct", host: "127.0.0.1", port: port, tls: false}
    credential = fn _renew? -> {:ok, MailServer.password()} end
    opts = [account: account, credential: credential, log: fn _event -> :ok end]
    {:ok, port: port, session: start_supervised!({Session, opts})}
  end

  test "reports new mail, but not the first state", %{port: port, session: session} do
    MailServer.append(port, "old")
    poll(session)
    refute_receive :sync, 100

    MailServer.append(port, "new")
    assert_receive {:log, %{event: :changed, via: :poll, events: [:new | _]}}, 1_000
    assert_receive :sync
  end

  test "notices a mail that came and went between two polls", %{port: port, session: session} do
    poller = poll(session)
    wait_for_state(poller)
    :sys.suspend(poller)
    MailServer.append_and_remove(port)
    :sys.resume(poller)

    assert_receive {:log, %{event: :changed, events: [:new]}}, 1_000
  end

  test "works after a spam move left INBOX selected", %{port: port, session: session} do
    MailServer.append(port, "spam")
    poll(session)
    move = %{uid: 1, uid_validity: 0, folder: "Spam"}
    assert {:ok, "Spam"} = Session.move_to_spam(session, move)
    MailServer.append(port, "new")
    assert_receive {:log, %{event: :changed, events: [:new | _]}}, 1_000
  end

  test "logs a failure once", %{session: session} do
    stop_supervised!(:server)
    poller = poll(session)
    assert_receive {:log, %{event: :poll_failed}}, 2_000
    send(poller, :poll)
    refute_receive {:log, %{event: :poll_failed}}, 200
  end

  defp wait_for_state(poller) do
    if :sys.get_state(poller).last == nil, do: wait_for_state(poller)
  end

  defp poll(session) do
    test = self()

    start_supervised!(
      {Poller,
       account: "acct",
       session: session,
       interval: 20,
       on_change: fn -> send(test, :sync) && :ok end,
       log: &send(test, {:log, &1})}
    )
  end
end
