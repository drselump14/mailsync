defmodule MailsyncImap.Session do
  @moduledoc """
  One logged-in connection per account, kept open so that a command does not have to
  connect and log in first. Commands of an account run one after another.

  A connection that was quiet for a while is checked with NOOP before it is used. A
  command itself is never sent twice: when the connection breaks in the middle, the
  server may have done it already.

  Folders are opened when a command needs them, so commands on different folders can
  alternate. A command names the UIDVALIDITY that its caller knows (0: none).
  """

  use GenServer

  alias ExImap.Client
  alias MailsyncImap.{Connection, EventLog, Mailbox, Wake}

  @timeout :timer.seconds(45)
  @read_timeout :timer.minutes(10)
  # Time for the last command to finish after the deadline to start it.
  @grace :timer.seconds(15)
  @check_timeout :timer.seconds(5)
  @check_after :timer.seconds(30)
  @keep_warm :timer.minutes(5)

  defstruct [
    :account,
    :credential,
    :log,
    :client_opts,
    :check_after,
    :client,
    :used_at,
    :junk,
    # The open folder: %{folder: name, uid_validity: n, read_only: boolean}
    :selected,
    lazy: false
  ]

  def child_spec(opts) do
    %{
      id: {__MODULE__, opts[:account].name, opts[:name]},
      start: {__MODULE__, :start_link, [opts]}
    }
  end

  @doc """
  Options: `:account`, `:credential`, `:name`, `:lazy` (connect at the first command
  instead of at once), and for tests `:log`, `:client_opts`, `:check_after`.
  """
  @spec start_link(keyword) :: GenServer.on_start()
  def start_link(opts) do
    {name, opts} = Keyword.pop(opts, :name)
    GenServer.start_link(__MODULE__, opts, if(name, do: [name: name], else: []))
  end

  @doc "Checks that the account can be reached; connects when needed."
  @spec check(GenServer.server(), timeout) :: :ok | {:error, term}
  def check(session, timeout \\ @timeout), do: run(session, :check, timeout)

  @doc "Logs in anew, to try a changed credential."
  @spec login(GenServer.server(), timeout) :: :ok | {:error, term}
  def login(session, timeout \\ @timeout), do: run(session, :login, timeout)

  @doc """
  Moves INBOX message `uid` to `folder`, or with `nil` to the account's spam folder.
  Returns the folder. `uid_validity` is what the caller knows of INBOX (0: nothing);
  when it differs, the UID means another message and nothing is moved.
  """
  @spec move_to_spam(GenServer.server(), map, timeout) :: {:ok, String.t()} | {:error, term}
  def move_to_spam(session, %{uid: _, uid_validity: _, folder: _} = move, timeout \\ @timeout),
    do: run(session, {:spam, move}, timeout)

  @doc "The state of INBOX: `:uid_next`, `:messages` and `:unseen`."
  @spec inbox(GenServer.server(), timeout) :: {:ok, map} | {:error, term}
  def inbox(session, timeout \\ @timeout), do: run(session, :inbox, timeout)

  @doc "The number of messages and the UIDVALIDITY of a folder."
  def status(session, folder), do: run(session, {:status, folder}, @read_timeout)

  @doc "The folders of the account. See `MailsyncImap.Mailbox.list/1`."
  def list(session), do: run(session, :list, @read_timeout)

  @doc "Opens a folder read-only and returns its present state."
  def examine(session, folder), do: run(session, {:examine, folder}, @read_timeout)

  @doc """
  Reads from a folder: `:uids`, `{:flags, set, since}`, `{:sizes, set}`,
  `{:bodies, uids}`, `{:message_ids, set}` or `{:find, ids}`. See `MailsyncImap.Mailbox`.
  """
  def read(session, folder, uid_validity, what),
    do: run(session, {:read, folder, uid_validity, what}, @read_timeout)

  @doc "Changes messages of a folder. See `MailsyncImap.Mailbox.write/2`."
  def write(session, folder, uid_validity, change),
    do: run(session, {:write, folder, uid_validity, change}, @read_timeout)

  @doc "Adds a message to a folder. See `MailsyncImap.Mailbox.append/4`."
  def append(session, folder, data, opts),
    do: run(session, {:append, folder, data, opts}, @read_timeout)

  defp run(session, command, timeout) do
    deadline = now() + timeout
    Connection.call(fn -> GenServer.call(session, {command, deadline}, timeout + @grace) end)
  end

  @impl true
  def init(opts) do
    Process.flag(:trap_exit, true)
    :ok = Wake.subscribe()
    Process.send_after(self(), :keep_warm, @keep_warm)
    defaults = [log: &EventLog.write/1, client_opts: [], check_after: @check_after]
    {:ok, struct!(__MODULE__, Keyword.merge(defaults, opts)), {:continue, :connect}}
  end

  @impl true
  def handle_continue(:connect, %{lazy: true} = st), do: {:noreply, st}

  def handle_continue(:connect, st) do
    {_result, st} = ready(st)
    {:noreply, st}
  end

  @impl true
  def handle_call({:login, _deadline}, _from, st) do
    {result, st} = st |> drop() |> ready()
    {:reply, result, st}
  end

  # The caller has given up on a command that waited too long, and told the user that
  # it failed: do not run it any more.
  def handle_call({command, deadline}, _from, st) do
    with {:ok, st} <- ready(st),
         {:in_time, true, st} <- {:in_time, now() < deadline, st} do
      {result, st} = execute(command, st)
      {:reply, result, after_command(result, st)}
    else
      {:in_time, false, st} -> {:reply, {:error, :timeout}, st}
      {{:error, _reason} = error, st} -> {:reply, error, st}
    end
  end

  @impl true
  def handle_info(:keep_warm, %{lazy: true, client: nil} = st) do
    Process.send_after(self(), :keep_warm, @keep_warm)
    {:noreply, st}
  end

  def handle_info(:keep_warm, st) do
    Process.send_after(self(), :keep_warm, @keep_warm)
    {_result, st} = ready(st)
    {:noreply, st}
  end

  def handle_info({:woke, _slept}, st), do: {:noreply, drop(st), {:continue, :connect}}

  def handle_info({:EXIT, client, _reason}, %{client: client} = st) do
    log(st, :session_lost, %{})
    {:noreply, forget(st)}
  end

  def handle_info(_message, st), do: {:noreply, st}

  # ---------------------------------------------------------------------------
  # Commands

  defp execute(:check, st), do: {:ok, st}

  defp execute(:inbox, st) do
    with {:ok, st} <- unselect(st),
         items = [:uid_next, :messages, :unseen],
         {:ok, status} <- Connection.call(fn -> Client.status(st.client, "INBOX", items) end) do
      {{:ok, Map.take(status, items)}, st}
    else
      error -> {error, st}
    end
  end

  defp execute({:status, folder}, st) do
    with {:ok, st} <- unselect(st),
         items = [:messages, :uid_validity],
         {:ok, status} <- Connection.call(fn -> Client.status(st.client, folder, items) end) do
      {{:ok, Map.take(status, items)}, st}
    else
      error -> {error, st}
    end
  end

  defp execute(:list, st), do: {Mailbox.list(st.client), st}

  # Always asks again: the caller wants the state of now.
  defp execute({:examine, folder}, st) do
    case Mailbox.examine(st.client, folder) do
      {:ok, state} -> {{:ok, state}, opened(st, folder, state.uid_validity, true)}
      error -> {error, %{st | selected: nil}}
    end
  end

  defp execute({:read, folder, uid_validity, what}, st) do
    with {:ok, st} <- open(st, folder, uid_validity, _read_only? = true),
         do: {read(st.client, what), st},
         else: ({:error, reason, st} -> {{:error, reason}, st})
  end

  defp execute({:write, folder, uid_validity, change}, st) do
    with {:ok, st} <- open(st, folder, uid_validity, _read_only? = false),
         do: {Mailbox.write(st.client, change), st},
         else: ({:error, reason, st} -> {{:error, reason}, st})
  end

  defp execute({:append, folder, data, opts}, st),
    do: {Mailbox.append(st.client, folder, data, opts), st}

  defp execute({:spam, move}, st) do
    with {:ok, folder, st} <- spam_folder(move.folder, st),
         {:ok, st} <- open(st, "INBOX", move.uid_validity, _read_only? = false) do
      {move(st.client, move.uid, folder), st}
    else
      {:error, reason, st} -> {{:error, reason}, st}
    end
  end

  defp read(client, :uids), do: Mailbox.uids(client)
  defp read(client, {:flags, set, since}), do: Mailbox.flags(client, set, since)
  defp read(client, {:sizes, set}), do: Mailbox.sizes(client, set)
  defp read(client, {:bodies, uids}), do: Mailbox.bodies(client, uids)

  defp read(client, {:message_ids, set}), do: Mailbox.message_ids(client, set)
  defp read(client, {:find, ids}), do: Mailbox.find(client, ids)

  defp move(client, uid, folder) do
    with {:ok, _copied} <- Connection.call(fn -> Client.uid_move(client, uid, folder) end),
         do: {:ok, folder}
  end

  # STATUS is not meant for the selected folder: it may show the state at SELECT.
  defp unselect(%{selected: nil} = st), do: {:ok, st}

  defp unselect(st) do
    with :ok <- Connection.call(fn -> Client.unselect(st.client) end),
         do: {:ok, %{st | selected: nil}}
  end

  # Opens the folder unless it is open, and refuses UIDs of another numbering. The
  # UIDVALIDITY of a folder cannot change while it is open.
  defp open(st, folder, uid_validity, read_only?) do
    with {:ok, st} <- ensure_open(st, folder, read_only?) do
      if uid_validity in [0, st.selected.uid_validity],
        do: {:ok, st},
        else: {:error, :uid_validity_changed, st}
    end
  end

  defp ensure_open(
         %{selected: %{folder: folder, read_only: read_only?}} = st,
         folder,
         read_only?
       ),
       do: {:ok, st}

  # Reading works in a folder that is open for changes too.
  defp ensure_open(%{selected: %{folder: folder, read_only: false}} = st, folder, true),
    do: {:ok, st}

  defp ensure_open(st, folder, read_only?) do
    case Connection.call(fn -> Client.select(st.client, folder, read_only: read_only?) end) do
      {:ok, selected} -> {:ok, opened(st, folder, selected.uid_validity, read_only?)}
      {:error, reason} -> {:error, reason, %{st | selected: nil}}
    end
  end

  defp opened(st, folder, uid_validity, read_only?) do
    %{st | selected: %{folder: folder, uid_validity: uid_validity, read_only: read_only?}}
  end

  defp spam_folder(nil = _folder, %{junk: nil} = st) do
    with gmail? when is_boolean(gmail?) <-
           Connection.call(fn -> Client.has_cap?(st.client, "X-GM-EXT-1") end),
         {:ok, folders} <- Connection.call(fn -> Client.list(st.client) end),
         {:ok, junk} <- find_junk(folders, gmail?) do
      {:ok, junk, %{st | junk: junk}}
    else
      {:error, reason} -> {:error, reason, st}
    end
  end

  defp spam_folder(nil = _folder, st), do: {:ok, st.junk, st}
  defp spam_folder(folder, st), do: {:ok, folder, st}

  @doc """
  The folder that LIST marks `\\Junk`, else one named Junk or Spam. Not by name on
  Gmail: when its spam folder is hidden from IMAP, a folder of that name is an
  ordinary label, and moving mail there reports nothing.
  """
  @spec find_junk([ExImap.ListData.t()], boolean) ::
          {:ok, String.t()} | {:error, :no_spam_folder | :gmail_spam_hidden}
  def find_junk(folders, gmail?) do
    marked = Enum.find(folders, &Enum.any?(&1.attrs, fn attr -> same?(attr, "\\Junk") end))
    named = Enum.find(folders, &(&1.mailbox |> base_name() |> String.downcase() |> spam_name?()))

    cond do
      marked -> {:ok, marked.mailbox}
      gmail? -> {:error, :gmail_spam_hidden}
      named -> {:ok, named.mailbox}
      true -> {:error, :no_spam_folder}
    end
  end

  defp same?(attr, name), do: String.downcase(to_string(attr)) == String.downcase(name)
  defp base_name(mailbox), do: mailbox |> String.split(["/", "."]) |> List.last()
  defp spam_name?(name), do: name in ["junk", "spam"]

  # ---------------------------------------------------------------------------
  # The connection

  # After NO or BAD the connection is fine. After anything else its state is unknown.
  defp after_command({:error, %ExImap.Error{}}, st), do: used(st)

  defp after_command({:error, kind}, st)
       when kind in [:no_spam_folder, :gmail_spam_hidden, :uid_validity_changed, :no_uidplus],
       do: used(st)

  defp after_command({:error, _reason}, st), do: drop(st)
  defp after_command(_ok, st), do: used(st)

  defp ready(%{client: nil} = st), do: connect(st)

  defp ready(st) do
    if now() - st.used_at < st.check_after, do: {:ok, st}, else: probe(st)
  end

  defp probe(st) do
    case Connection.call(fn -> Client.noop(st.client, timeout: @check_timeout) end) do
      :ok -> {:ok, used(st)}
      {:error, _reason} -> st |> drop() |> connect()
    end
  end

  defp connect(st) do
    started = now()

    with {:open, {:ok, client}} <- {:open, Connection.open(st.account, st.client_opts)},
         {:login, _client, :ok} <- {:login, client, Connection.login(client, st.credential)} do
      log(st, :session_ready, %{took_ms: now() - started})
      {:ok, used(%{st | client: client})}
    else
      {:open, {:error, reason}} ->
        failed(st, reason)

      {:login, client, {:error, reason}} ->
        Connection.drop(client)
        failed(st, reason)
    end
  end

  defp failed(st, reason) do
    log(st, :session_failed, %{reason: Connection.describe(reason)})
    {{:error, reason}, st}
  end

  defp drop(st) do
    Connection.drop(st.client)
    forget(st)
  end

  defp forget(st), do: %{st | client: nil, junk: nil, selected: nil}
  defp used(st), do: %{st | used_at: now()}

  defp log(st, event, details),
    do: details |> Map.merge(%{event: event, account: st.account.name}) |> st.log.()

  defp now, do: System.monotonic_time(:millisecond)
end
