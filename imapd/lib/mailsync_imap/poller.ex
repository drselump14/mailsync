defmodule MailsyncImap.Poller do
  @moduledoc """
  Asks for the state of INBOX every few seconds, on the warm connection.

  Gmail looks for changes about every 30 seconds per IDLE connection, and says
  nothing about a mail that came and went in between. The state holds UIDNEXT, which
  goes up with every new mail and never down, so such a mail is still noticed.

  The first state is only remembered: the watcher reports when it connects.
  """

  use GenServer

  alias MailsyncImap.{Connection, EventLog, Session}

  @error_wait :timer.minutes(1)
  @needs_auth_wait :timer.minutes(5)

  defstruct [:account, :session, :interval, :on_change, :log, :last, failing?: false]

  def child_spec(opts),
    do: %{id: {__MODULE__, opts[:account]}, start: {__MODULE__, :start_link, [opts]}}

  @doc "Options: `:account` (name), `:session`, `:interval` (ms), `:on_change`, and for tests `:log`."
  @spec start_link(keyword) :: GenServer.on_start()
  def start_link(opts), do: GenServer.start_link(__MODULE__, opts)

  @impl true
  def init(opts) do
    send(self(), :poll)
    {:ok, struct!(__MODULE__, Keyword.merge([log: &EventLog.write/1], opts))}
  end

  @impl true
  def handle_info(:poll, st) do
    {wait, st} = st.session |> Session.inbox() |> polled(st)
    Process.send_after(self(), :poll, wait)
    {:noreply, st}
  end

  # A late reply of a session call that timed out.
  def handle_info(_message, st), do: {:noreply, st}

  defp polled({:ok, inbox}, st) do
    if st.last == nil, do: log(st, :poll_started, %{interval_ms: st.interval})

    case changes(st.last, inbox) do
      [] -> :ok
      events -> report(events, st)
    end

    {st.interval, %{st | last: inbox, failing?: false}}
  end

  # Logged once, not on every try. The last state stays, so that a change made
  # meanwhile is found afterwards.
  defp polled({:error, reason}, st) do
    unless st.failing?, do: log(st, :poll_failed, %{reason: Connection.describe(reason)})
    {error_wait(reason), %{st | failing?: true}}
  end

  defp error_wait({:needs_auth, _text}), do: @needs_auth_wait
  defp error_wait(_reason), do: @error_wait

  @doc "What differs between two states: `:new`, `:count` and `:unseen`."
  @spec changes(map | nil, map) :: [atom]
  def changes(nil = _last, _inbox), do: []

  def changes(last, inbox) do
    for {key, event} <- [uid_next: :new, messages: :count, unseen: :unseen],
        last[key] != inbox[key],
        do: event
  end

  defp report(events, st) do
    log(st, :changed, %{events: events})

    with {:error, reason} <- st.on_change.(),
         do: log(st, :sync_request_failed, %{reason: Connection.describe(reason)})
  end

  defp log(st, event, details) do
    details
    |> Map.merge(%{event: event, account: st.account, folder: "INBOX", via: :poll})
    |> st.log.()
  end
end
