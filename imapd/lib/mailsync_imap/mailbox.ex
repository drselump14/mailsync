defmodule MailsyncImap.Mailbox do
  @moduledoc """
  What a sync does on the server, over a logged-in client. Only `write/2` and
  `append/4` change mail.
  """

  alias ExImap.{Client, Message, SearchData}
  alias MailsyncImap.Connection

  # A folder with 100,000 mails, or one large mail over a slow line.
  @timeout :timer.minutes(5)

  @type flags :: %{uid: pos_integer, flags: [String.t()]}

  @spec list(pid) :: {:ok, %{folders: [map], gmail: boolean}} | {:error, term}
  def list(client) do
    with {:ok, folders} <- call(fn -> Client.list(client, "", "*", timeout: @timeout) end),
         gmail? when is_boolean(gmail?) <- call(fn -> Client.has_cap?(client, "X-GM-EXT-1") end) do
      folders = for f <- folders, do: %{name: f.mailbox, delim: f.delim || "", attrs: f.attrs}
      {:ok, %{folders: folders, gmail: gmail?}}
    end
  end

  @doc "Opens a folder read-only. `:modseq` is 0 without CONDSTORE."
  @spec examine(pid, String.t()) :: {:ok, map} | {:error, term}
  def examine(client, folder) do
    with condstore? when is_boolean(condstore?) <-
           call(fn -> Client.has_cap?(client, "CONDSTORE") end),
         opts = [condstore: condstore?, timeout: @timeout],
         {:ok, s} <- call(fn -> Client.examine(client, folder, opts) end) do
      {:ok,
       %{
         messages: s.num_messages || 0,
         uid_next: s.uid_next || 0,
         uid_validity: s.uid_validity || 0,
         modseq: s.highest_modseq || 0
       }}
    end
  end

  @spec uids(pid) :: {:ok, [pos_integer]} | {:error, term}
  def uids(client) do
    with {:ok, found} <- call(fn -> Client.uid_search(client, [all: true], timeout: @timeout) end),
         do: {:ok, SearchData.nums(found)}
  end

  @doc "Flags of the messages in `set`; only those changed after MODSEQ `since`, unless it is 0."
  @spec flags(pid, String.t(), non_neg_integer) :: {:ok, [flags]} | {:error, term}
  def flags(client, set, since) do
    opts = if since > 0, do: [changed_since: since], else: []

    with {:ok, messages} <- fetch(client, set, [:flags], opts),
         do:
           {:ok,
            for(
              %{uid: uid, flags: flags} when uid != nil and flags != nil <- messages,
              do: %{uid: uid, flags: flags}
            )}
  end

  @spec sizes(pid, String.t()) :: {:ok, [{pos_integer, non_neg_integer}]} | {:error, term}
  def sizes(client, set) do
    with {:ok, messages} <- fetch(client, set, [:rfc822_size], []),
         do:
           {:ok,
            for(%{uid: uid, rfc822_size: size} when size != nil <- messages, do: {uid, size})}
  end

  @doc "Whole messages. BODY.PEEK, so they stay unread."
  @spec bodies(pid, [pos_integer]) :: {:ok, [map]} | {:error, term}
  def bodies(client, uids) do
    with {:ok, messages} <- fetch(client, uids, [:flags, :internal_date, {:body_peek, []}], []) do
      # Flag updates of other clients may arrive in between: they have no body.
      {:ok,
       for message <- messages, body = Message.body_section(message, "") do
         %{uid: message.uid, flags: message.flags || [], date: message.internal_date, body: body}
       end}
    end
  end

  @message_id [section: {:header_fields, ["Message-ID"]}]

  @doc "The Message-ID header line of each message, as sent by the server."
  @spec message_ids(pid, term) :: {:ok, [map]} | {:error, term}
  def message_ids(client, set) do
    with {:ok, messages} <- fetch(client, set, [{:body_peek, @message_id}], []) do
      {:ok,
       for message <- messages, header = Message.body_section(message, @message_id) do
         %{uid: message.uid, header: header}
       end}
    end
  end

  @doc """
  The messages of the open folder whose Message-ID contains one of `ids`, in the form of
  `message_ids/2`. The caller has to compare: SEARCH matches parts of a header too.
  """
  @spec find(pid, [String.t()]) :: {:ok, [map]} | {:error, term}
  def find(client, ids) do
    case search_all(client, ids) do
      {:ok, []} -> {:ok, []}
      {:ok, uids} -> message_ids(client, uids)
      error -> error
    end
  end

  defp search_all(client, ids) do
    Enum.reduce_while(ids, {:ok, []}, fn id, {:ok, uids} ->
      case call(fn ->
             Client.uid_search(client, [header: {"Message-ID", id}], timeout: @timeout)
           end) do
        {:ok, found} -> {:cont, {:ok, SearchData.nums(found) ++ uids}}
        error -> {:halt, error}
      end
    end)
  end

  @doc """
  Changes messages of the open folder: `{:store, set, add, remove}`, `{:move, set, folder}`
  or `{:delete, set}`.

  Moving and deleting need UIDPLUS (or MOVE). Without it only a plain EXPUNGE is left,
  which also deletes what other programs marked as deleted.
  """
  @spec write(pid, tuple) :: :ok | {:error, term}
  def write(client, {:store, set, add, remove}) do
    with :ok <- store(client, set, :add, add), do: store(client, set, :remove, remove)
  end

  def write(client, {:move, set, folder}) do
    with :ok <- require_cap(client, ["MOVE", "UIDPLUS"]),
         {:ok, _copied} <- call(fn -> Client.uid_move(client, set, folder, timeout: @timeout) end),
         do: :ok
  end

  def write(client, {:delete, set}) do
    with :ok <- require_cap(client, ["UIDPLUS"]),
         :ok <- store(client, set, :add, ["\\Deleted"]),
         {:ok, _gone} <- call(fn -> Client.uid_expunge(client, set, timeout: @timeout) end),
         do: :ok
  end

  defp store(_client, _set, _op, []), do: :ok

  defp store(client, set, op, flags) do
    opts = [silent: true, timeout: @timeout]

    with {:ok, _messages} <- call(fn -> Client.uid_store(client, set, op, flags, opts) end),
         do: :ok
  end

  defp require_cap(client, caps) do
    call(fn ->
      if Enum.any?(caps, &Client.has_cap?(client, &1)), do: :ok, else: {:error, :no_uidplus}
    end)
  end

  @doc "Adds a message. The UIDs are 0 when the server does not tell."
  @spec append(pid, String.t(), iodata, keyword) :: {:ok, map} | {:error, term}
  def append(client, folder, data, opts) do
    opts = [timeout: @timeout] ++ opts

    with {:ok, added} <- call(fn -> Client.append(client, folder, data, opts) end),
         do: {:ok, %{uid: added.uid || 0, uid_validity: added.uid_validity || 0}}
  end

  defp fetch(client, set, items, opts) do
    opts = [timeout: @timeout] ++ opts
    call(fn -> Client.uid_fetch(client, set, [:uid | items], opts) end)
  end

  defp call(fun), do: Connection.call(fun)
end
