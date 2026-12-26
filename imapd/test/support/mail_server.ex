defmodule MailsyncImap.MailServer do
  @moduledoc false
  # An in-memory IMAP server with the user "u", password "pass".

  import ExUnit.Callbacks

  alias ExImap.{Client, MemServer, Server}
  alias ExImap.Server.CreateOptions

  def start(folders) do
    mem = start_supervised!(MemServer)
    user = start_supervised!(%{id: :user, start: {MemServer.User, :start_link, ["u", "pass"]}})

    for {name, special_use} <- folders do
      :ok = MemServer.User.create(user, name, %CreateOptions{special_use: special_use})
    end

    :ok = MemServer.add_user(mem, user)
    mem
  end

  def serve(mem, port \\ 0) do
    opts = [
      port: port,
      caps: ["IMAP4rev1", "IDLE", "MOVE", "UIDPLUS", "UNSELECT", "SPECIAL-USE"],
      insecure_auth: true,
      new_session: fn _conn -> {:ok, MemServer.new_session(mem)} end
    ]

    %{id: :server, start: {Server, :start_link, [opts]}} |> start_supervised!() |> Server.port()
  end

  def password, do: %{auth: :password, user: "u", secret: "pass"}

  def append(port, subject) do
    with_client(port, fn client ->
      {:ok, _} = Client.append(client, "INBOX", "Subject: #{subject}\r\n\r\nhello\r\n")
    end)
  end

  @doc "Adds a mail and removes it at once."
  def append_and_remove(port) do
    with_client(port, fn client ->
      {:ok, %{uid: uid}} = Client.append(client, "INBOX", "Subject: quick\r\n\r\nhello\r\n")
      {:ok, _} = Client.select(client, "INBOX")
      {:ok, _} = Client.uid_store(client, uid, :add, ["\\Deleted"], silent: true)
      {:ok, _} = Client.uid_expunge(client, uid)
    end)
  end

  def count(port, folder) do
    with_client(port, fn client ->
      {:ok, status} = Client.status(client, folder, [:messages])
      status.messages
    end)
  end

  defp with_client(port, fun) do
    {:ok, client} = Client.start_link(host: "127.0.0.1", port: port)
    :ok = Client.login(client, "u", "pass")
    result = fun.(client)
    :ok = Client.logout(client)
    result
  end
end
