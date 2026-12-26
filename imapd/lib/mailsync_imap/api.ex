defmodule MailsyncImap.Api do
  @moduledoc """
  The unix socket on which the Go side asks for IMAP work: one JSON line with the
  request, one with the reply.

      {"cmd":"check","account":"work"}
      {"cmd":"spam","account":"work","uid":7,"uid_validity":3,"folder":""}

  `{"cmd":"login","account":"work"}` logs in anew, to try a changed password.

  For a sync, on a connection of its own so that it does not hold up the others:

      {"cmd":"list","account":"work"}
      {"cmd":"select","account":"work","folder":"INBOX"}
      {"cmd":"status","account":"work","folder":"INBOX"}
      {"cmd":"uids", "folder":"INBOX","uid_validity":3, ...}
      {"cmd":"flags","folder":"INBOX","uid_validity":3,"set":"1:*","since":0, ...}
      {"cmd":"fetch","folder":"INBOX","uid_validity":3,"set":"4,7:9", ...}

  `fetch` answers with a line `{"ok":true,"message":{...,"size":n}}` and n bytes for
  each mail, then `{"ok":true}`.

      {"cmd":"message_ids","folder":"INBOX","uid_validity":3,"set":"4", ...}
      {"cmd":"find","folder":"Archive","ids":["<1@example.com>"], ...}

  These answer with the Message-ID header lines in base64. The next ones change mail:

      {"cmd":"store", "folder":"INBOX","uid_validity":3,"set":"4","add":["\\\\Seen"],"remove":[], ...}
      {"cmd":"move",  "folder":"INBOX","uid_validity":3,"set":"4","to":"Archive", ...}
      {"cmd":"delete","folder":"INBOX","uid_validity":3,"set":"4", ...}
      {"cmd":"append","folder":"Archive","add":[],"date":"2026-01-02T03:04:05Z","size":n, ...}

  The n bytes of the mail follow the `append` line. Commands that change mail, `spam`
  too, are refused unless the service was started with `writes: true`.

  The reply is `{"ok":true}`, with `"folder"` for spam, or
  `{"ok":false,"kind":"...","error":"..."}`. Only the user can open the socket.
  """

  use GenServer

  alias MailsyncImap.Session

  # A set of single UIDs of a large folder can be long.
  @max_request 4_000_000
  @read_timeout 5_000
  @max_mail 250_000_000
  @chunk 1_000_000
  @changes ~w(spam store move delete append)
  @flags ~w(\\Seen \\Answered \\Flagged \\Deleted \\Draft)
  # Mails are read from the server in portions of about this many bytes.
  @portion 16_000_000

  @doc """
  Options: `:path`, and `:sessions`, a map of account names to `%{commands: session,
  sync: session}`, and `:writes` (default false).
  """
  @spec start_link(keyword) :: GenServer.on_start()
  def start_link(opts), do: GenServer.start_link(__MODULE__, opts)

  @impl true
  def init(opts) do
    path = Keyword.fetch!(opts, :path)

    with :ok <- remove_stale(path),
         {:ok, listener} <- :gen_tcp.listen(0, socket_opts() ++ [ip: {:local, path}]),
         :ok <- File.chmod(path, 0o600) do
      sessions = Keyword.fetch!(opts, :sessions)
      writes? = Keyword.get(opts, :writes, false)
      {:ok, _acceptor} = Task.start_link(fn -> accept(listener, {sessions, writes?}) end)
      {:ok, listener}
    else
      {:error, reason} -> {:stop, reason}
    end
  end

  defp socket_opts, do: [:binary, active: false, packet: :raw]

  # A socket that still answers belongs to a running service.
  defp remove_stale(path) do
    case :gen_tcp.connect({:local, path}, 0, [], 1_000) do
      {:ok, _conn} -> {:error, :already_running}
      {:error, :enoent} -> :ok
      {:error, _reason} -> File.rm(path)
    end
  end

  # Each client has its own process: a slow account must not hold up the others.
  defp accept(listener, access) do
    {:ok, conn} = :gen_tcp.accept(listener)
    {:ok, pid} = Task.start(fn -> serve(conn, access) end)
    _ = :gen_tcp.controlling_process(conn, pid)
    accept(listener, access)
  end

  defp serve(conn, access) do
    with {:ok, line, rest} <- read_line(conn, ""), do: answer(conn, line, rest, access)
    :gen_tcp.close(conn)
  end

  defp read_line(conn, read) when byte_size(read) <= @max_request do
    case :binary.split(read, "\n") do
      [line, rest] ->
        {:ok, line, rest}

      [_part] ->
        with {:ok, more} <- :gen_tcp.recv(conn, 0, @read_timeout),
             do: read_line(conn, read <> more)
    end
  end

  defp read_line(_conn, _read), do: {:error, :too_long}

  # The mail is read first in any case: the client sends it before it waits for a reply.
  defp answer(conn, line, rest, {sessions, writes?}) do
    with {:ok, request} <- decode(line),
         {:ok, request} <- read_mail(conn, request, rest),
         :ok <- allowed(request, writes?),
         {:ok, sessions} <- sessions(request, sessions) do
      run(request, sessions, conn)
    else
      {:error, kind} -> failure(kind)
    end
    |> then(&send_line(conn, &1))
  end

  defp read_mail(conn, %{"cmd" => "append", "size" => size} = request, rest)
       when is_integer(size) and size in 1..@max_mail do
    with {:ok, data} <- read_exactly(conn, size - byte_size(rest), [rest]),
         do: {:ok, Map.put(request, "data", data)}
  end

  defp read_mail(_conn, request, _rest), do: {:ok, request}

  defp read_exactly(_conn, 0, read), do: {:ok, read |> Enum.reverse() |> IO.iodata_to_binary()}
  defp read_exactly(_conn, missing, _read) when missing < 0, do: {:error, :bad_request}

  defp read_exactly(conn, missing, read) do
    case :gen_tcp.recv(conn, min(missing, @chunk), @read_timeout) do
      {:ok, more} -> read_exactly(conn, missing - byte_size(more), [more | read])
      {:error, _reason} -> {:error, :bad_request}
    end
  end

  defp allowed(%{"cmd" => cmd}, false = _writes?) when cmd in @changes, do: {:error, :read_only}
  defp allowed(_request, _writes?), do: :ok

  defp send_line(conn, reply), do: :gen_tcp.send(conn, [JSON.encode!(reply), "\n"])

  defp decode(line) do
    case JSON.decode(line) do
      {:ok, %{"cmd" => _cmd} = request} -> {:ok, request}
      _other -> {:error, :bad_request}
    end
  end

  defp sessions(%{"account" => account}, sessions) when is_map_key(sessions, account),
    do: {:ok, sessions[account]}

  defp sessions(_request, _sessions), do: {:error, :unknown_account}

  defp run(%{"cmd" => "check"}, sessions, _conn),
    do: sessions.commands |> Session.check() |> reply()

  defp run(%{"cmd" => "login"}, sessions, _conn),
    do: sessions.commands |> Session.login() |> reply()

  defp run(%{"cmd" => "status", "folder" => folder}, sessions, _conn) when is_binary(folder),
    do: sessions.sync |> Session.status(folder) |> state()

  defp run(%{"cmd" => "list"}, sessions, _conn), do: sessions.sync |> Session.list() |> state()

  defp run(%{"cmd" => "select", "folder" => folder}, sessions, _conn) when is_binary(folder),
    do: sessions.sync |> Session.examine(folder) |> state()

  defp run(
         %{"cmd" => cmd, "folder" => folder, "uid_validity" => validity} = request,
         sessions,
         conn
       )
       when cmd in ["uids", "flags", "fetch"] and is_binary(folder) and is_integer(validity) do
    read = &Session.read(sessions.sync, folder, validity, &1)

    case {cmd, set(request)} do
      {"uids", _set} ->
        :uids |> read.() |> state(:uids)

      {"flags", {:ok, set}} ->
        {:flags, set, Map.get(request, "since", 0)} |> read.() |> state(:messages)

      {"fetch", {:ok, set}} ->
        fetch(conn, read, set)

      {_cmd, :error} ->
        failure(:bad_request)
    end
  end

  defp run(%{"cmd" => "find", "folder" => folder, "ids" => ids}, sessions, _conn)
       when is_binary(folder) and is_list(ids) do
    if Enum.all?(ids, &printable?/1),
      do: sessions.sync |> Session.read(folder, 0, {:find, ids}) |> headers(),
      else: failure(:bad_request)
  end

  defp run(%{"cmd" => "append", "folder" => folder, "data" => data} = request, sessions, _conn)
       when is_binary(folder) do
    with {:ok, flags} <- flags(request, "add"),
         {:ok, date} <- date_option(request) do
      sessions.sync |> Session.append(folder, data, [flags: flags] ++ date) |> state()
    else
      :error -> failure(:bad_request)
    end
  end

  defp run(%{"cmd" => cmd, "folder" => folder, "uid_validity" => validity} = request, sessions, _)
       when cmd in ["message_ids", "store", "move", "delete"] and is_binary(folder) and
              is_integer(validity) do
    with {:ok, set} <- set(request),
         {:ok, command} <- command(cmd, set, request) do
      change(command, sessions.sync, folder, validity)
    else
      :error -> failure(:bad_request)
    end
  end

  defp run(%{"cmd" => "spam", "uid" => uid} = request, sessions, _conn)
       when is_integer(uid) and uid in 1..0xFFFFFFFF do
    move = %{
      uid: uid,
      uid_validity: Map.get(request, "uid_validity", 0),
      folder: request |> Map.get("folder", "") |> folder()
    }

    sessions.commands |> Session.move_to_spam(move) |> reply()
  end

  defp run(_request, _sessions, _conn), do: failure(:bad_request)

  defp command("message_ids", set, _request), do: {:ok, {:message_ids, set}}
  defp command("delete", set, _request), do: {:ok, {:delete, set}}

  defp command("move", set, %{"to" => to}) when is_binary(to) and to != "",
    do: {:ok, {:move, set, to}}

  defp command("store", set, request) do
    with {:ok, add} <- flags(request, "add"),
         {:ok, remove} <- flags(request, "remove"),
         do: {:ok, {:store, set, add, remove}}
  end

  defp command(_cmd, _set, _request), do: :error

  defp change({:message_ids, _set} = what, session, folder, validity),
    do: session |> Session.read(folder, validity, what) |> headers()

  defp change(change, session, folder, validity),
    do: session |> Session.write(folder, validity, change) |> reply()

  defp flags(request, key) do
    flags = Map.get(request, key, [])
    if is_list(flags) and Enum.all?(flags, &(&1 in @flags)), do: {:ok, flags}, else: :error
  end

  defp date_option(%{"date" => date}) when is_binary(date) do
    with {:ok, date, _offset} <- DateTime.from_iso8601(date),
         do: {:ok, [internal_date: date]},
         else: (_invalid -> :error)
  end

  defp date_option(_request), do: {:ok, []}

  defp printable?(id), do: is_binary(id) and id =~ ~r/\A[\x21-\x7e]+\z/

  defp headers({:ok, messages}) do
    messages = for m <- messages, do: %{m | header: Base.encode64(m.header)}
    %{ok: true, messages: messages}
  end

  defp headers({:error, reason}), do: failure(reason)

  defp set(%{"set" => set}) when is_binary(set) do
    with {:ok, _parsed} <- ExImap.NumSet.parse(set), do: {:ok, set}, else: (_invalid -> :error)
  end

  defp set(_request), do: :error

  defp fetch(conn, read, set) do
    with {:ok, sizes} <- read.({:sizes, set}),
         :ok <- sizes |> portions() |> each_ok(&send_portion(conn, read, &1)),
         do: %{ok: true},
         else: ({:error, reason} -> failure(reason))
  end

  defp send_portion(conn, read, uids) do
    with {:ok, messages} <- read.({:bodies, uids}), do: each_ok(messages, &send_message(conn, &1))
  end

  defp send_message(conn, %{body: body} = message) do
    head =
      message
      |> Map.delete(:body)
      |> Map.update!(:date, &date/1)
      |> Map.put(:size, byte_size(body))

    with :ok <- send_line(conn, %{ok: true, message: head}), do: :gen_tcp.send(conn, body)
  end

  defp date(nil), do: "0001-01-01T00:00:00Z"
  defp date(date), do: DateTime.to_iso8601(date)

  defp each_ok(list, fun) do
    Enum.reduce_while(list, :ok, fn item, :ok ->
      case fun.(item) do
        :ok -> {:cont, :ok}
        error -> {:halt, error}
      end
    end)
  end

  @doc "Groups UIDs so that their mails together have about `max` bytes; a larger mail is alone."
  @spec portions([{pos_integer, non_neg_integer}], pos_integer) :: [[pos_integer]]
  def portions(sizes, max \\ @portion) do
    Enum.chunk_while(
      sizes,
      {[], 0},
      fn
        {uid, size}, {uids, total} when uids != [] and total + size > max ->
          {:cont, Enum.reverse(uids), {[uid], size}}

        {uid, size}, {uids, total} ->
          {:cont, {[uid | uids], total + size}}
      end,
      fn
        {[], _total} -> {:cont, nil}
        {uids, _total} -> {:cont, Enum.reverse(uids), nil}
      end
    )
  end

  defp state({:ok, state}), do: Map.put(state, :ok, true)
  defp state({:error, reason}), do: failure(reason)
  defp state({:ok, value}, key), do: %{:ok => true, key => value}
  defp state({:error, reason}, _key), do: failure(reason)

  defp folder(""), do: nil
  defp folder(name) when is_binary(name), do: name

  defp reply(:ok), do: %{ok: true}
  defp reply({:ok, folder}), do: %{ok: true, folder: folder}
  defp reply({:error, reason}), do: failure(reason)

  defp failure({:needs_auth, text}), do: failure(:needs_auth, text)
  defp failure({kind, text}) when is_atom(kind) and is_binary(text), do: failure(kind, text)
  defp failure(%ExImap.Error{} = error), do: failure(:server, Exception.message(error))
  defp failure(kind) when is_atom(kind), do: failure(kind, message(kind))
  defp failure(_reason), do: failure(:other, "IMAP connection failed")

  defp failure(kind, text), do: %{ok: false, kind: kind, error: text}

  defp message(:no_spam_folder), do: "no spam folder on the server (set spam_folder)"

  defp message(:gmail_spam_hidden),
    do: "Gmail hides its Spam folder: turn on Settings > Labels > Spam > Show in IMAP"

  defp message(:uid_validity_changed), do: "the folder was renumbered on the server (sync first)"

  defp message(:no_uidplus),
    do: "the server cannot remove single messages (no UIDPLUS); nothing was removed"

  defp message(:read_only), do: "the service may not change mail (MAILSYNC_IMAP_WRITES is off)"
  defp message(:unknown_account), do: "the IMAP service does not serve this account"
  defp message(:bad_request), do: "bad request"
  defp message(kind), do: "IMAP connection failed: #{kind}"
end
