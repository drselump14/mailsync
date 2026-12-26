defmodule MailsyncImap.Watcher do
  @moduledoc """
  Keeps one read-only IDLE connection on a folder and calls `:on_change` when the
  server reports a change.

  It also calls `:on_change` each time IDLE starts, because changes made while there
  was no connection are not reported later. The folder is opened with EXAMINE, so a
  watcher cannot change mail.

  Options: `:account`, `:folder`, `:credential` (called with `renew?`), `:on_change`,
  and for tests `:log`, `:backoff` (`{first, max}`) and `:client_opts`.
  """

  use GenServer

  alias ExImap.Client
  alias MailsyncImap.{Connection, EventLog, Wake}

  @backoff {:timer.seconds(1), :timer.minutes(1)}
  @needs_auth_wait :timer.minutes(5)
  # A connection that lasted this long was fine: start again with a short wait.
  @stable :timer.minutes(2)
  # Several updates usually arrive together.
  @settle 100
  # Shorter than the 28 minute default, so that a hanging server is found sooner.
  @idle_restart :timer.minutes(9)

  defstruct [
    :account,
    :folder,
    :credential,
    :on_change,
    :log,
    :backoff,
    :client_opts,
    :client,
    :ready_at,
    :closed,
    :settle,
    :retry,
    failures: 0
  ]

  def child_spec(opts) do
    id = {__MODULE__, opts[:account].name, opts[:folder]}
    %{id: id, start: {__MODULE__, :start_link, [opts]}}
  end

  @spec start_link(keyword) :: GenServer.on_start()
  def start_link(opts), do: GenServer.start_link(__MODULE__, opts)

  @impl true
  def init(opts) do
    # A lost client is handled here. A crashed watcher still takes its client along.
    Process.flag(:trap_exit, true)
    :ok = Wake.subscribe()
    defaults = [log: &EventLog.write/1, backoff: @backoff, client_opts: []]
    {:ok, struct!(__MODULE__, Keyword.merge(defaults, opts)), {:continue, :connect}}
  end

  @impl true
  def handle_continue(:connect, st), do: {:noreply, connect(st)}

  @impl true
  def handle_info({:retry, ref}, %{retry: {ref, _timer}} = st), do: {:noreply, connect(st)}

  def handle_info({:woke, slept}, st) do
    log(st, :woke, %{slept_ms: slept})
    {:noreply, st |> drop_client() |> cancel_retry() |> Map.put(:failures, 0) |> connect()}
  end

  def handle_info({:ex_imap, client, event}, %{client: client} = st),
    do: {:noreply, handle_event(event, st)}

  def handle_info({:EXIT, client, _reason}, %{client: client} = st) do
    {:noreply, retry(%{st | client: nil}, st.closed || :closed)}
  end

  def handle_info(:settled, st) do
    log(st, :changed, %{events: Enum.reverse(st.settle)})
    {:noreply, report(%{st | settle: nil})}
  end

  # Late messages of a former client, exits of finished tasks and stale timers.
  def handle_info(_message, st), do: {:noreply, st}

  defp handle_event({:closed, reason}, st), do: %{st | closed: st.closed || reason}
  defp handle_event({:bye, text}, st), do: %{st | closed: {:bye, text}}
  defp handle_event({:exists, _count}, st), do: changed(st, :exists)
  defp handle_event({:expunge, _seq}, st), do: changed(st, :expunge)
  defp handle_event({:vanished, _earlier?, _uids}, st), do: changed(st, :expunge)
  defp handle_event({:fetch, _message}, st), do: changed(st, :flags)
  defp handle_event(_event, st), do: st

  defp changed(%{settle: nil} = st, kind) do
    Process.send_after(self(), :settled, @settle)
    %{st | settle: [kind]}
  end

  defp changed(st, kind), do: %{st | settle: [kind | st.settle]}

  # ---------------------------------------------------------------------------
  # Connecting

  defp connect(st) do
    started = now()
    st = %{st | retry: nil, closed: nil}

    with {:ok, client} <- open(st),
         st = %{st | client: client},
         {:open, st, :ok} <- {:open, st, watch(st)} do
      log(st, :ready, %{took_ms: now() - started})
      report(%{st | ready_at: now()})
    else
      {:open, st, {:error, reason}} -> st |> drop_client() |> retry(reason)
      {:error, reason} -> retry(st, reason)
    end
  end

  defp open(st) do
    opts = Keyword.merge([idle_restart: @idle_restart], st.client_opts)
    Connection.open(st.account, opts)
  end

  defp watch(st) do
    with :ok <- Connection.login(st.client, st.credential),
         {:ok, _mailbox} <- Connection.call(fn -> Client.examine(st.client, st.folder) end) do
      Connection.call(fn -> Client.idle(st.client) end)
    end
  end

  # ---------------------------------------------------------------------------
  # Losing the connection

  defp drop_client(st) do
    Connection.drop(st.client)
    %{st | client: nil}
  end

  defp retry(st, reason) do
    failures = if stable?(st), do: 1, else: st.failures + 1
    wait = wait(reason, failures, st.backoff)
    log(st, :lost, %{reason: Connection.describe(reason), retry_ms: wait})

    ref = make_ref()
    timer = Process.send_after(self(), {:retry, ref}, wait)
    %{st | failures: failures, ready_at: nil, retry: {ref, timer}}
  end

  defp stable?(%{ready_at: nil}), do: false
  defp stable?(%{ready_at: ready_at}), do: now() - ready_at >= @stable

  defp wait({:needs_auth, _text}, _failures, _backoff), do: @needs_auth_wait
  defp wait(_reason, failures, {first, max}), do: min(first * 2 ** min(failures - 1, 20), max)

  defp cancel_retry(%{retry: nil} = st), do: st

  defp cancel_retry(%{retry: {_ref, timer}} = st) do
    Process.cancel_timer(timer)
    %{st | retry: nil}
  end

  # ---------------------------------------------------------------------------

  defp report(st) do
    with {:error, reason} <- st.on_change.(),
         do: log(st, :sync_request_failed, %{reason: Connection.describe(reason)})

    st
  end

  defp log(st, event, details) do
    %{event: event, account: st.account.name, folder: st.folder}
    |> Map.merge(details)
    |> st.log.()
  end

  defp now, do: System.monotonic_time(:millisecond)
end
