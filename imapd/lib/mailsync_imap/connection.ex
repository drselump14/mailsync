defmodule MailsyncImap.Connection do
  @moduledoc "Opens, logs in and drops IMAP clients, for `Watcher` and `Session`."

  alias ExImap.{Client, Error, SASL}
  alias MailsyncImap.Account

  @type credential_fun :: (renew? :: boolean -> {:ok, map} | {:error, term})

  @doc "Connects. The client is linked to the caller, which also gets its events."
  @spec open(Account.t(), keyword) :: {:ok, pid} | {:error, term}
  def open(account, opts) do
    [host: account.host, port: account.port, tls: account.tls, subscriber: self()]
    |> Keyword.merge(opts)
    |> Client.start_link()
  end

  @doc """
  Logs in. The server may refuse a token that has not expired yet, so an OAuth token
  is renewed once. `{:error, {:needs_auth, text}}` means that only the user can help.
  """
  @spec login(pid, credential_fun) :: :ok | {:error, term}
  def login(client, credential), do: login(client, credential, false)

  defp login(client, credential, renew?) do
    with {:ok, secret} <- credential.(renew?) do
      client |> authenticate(secret) |> login_result(client, credential, secret, renew?)
    end
  end

  defp login_result({:error, %Error{type: :no}}, client, credential, %{auth: :xoauth2}, false),
    do: login(client, credential, true)

  defp login_result({:error, %Error{type: :no, text: text}}, _client, _credential, _secret, _),
    do: {:error, {:needs_auth, text}}

  defp login_result(result, _client, _credential, _secret, _renewed?), do: result

  defp authenticate(client, %{auth: :password, user: user, secret: secret}),
    do: call(fn -> Client.login(client, user, secret) end)

  defp authenticate(client, %{auth: :xoauth2, user: user, secret: secret}),
    do: call(fn -> Client.authenticate(client, SASL.xoauth2(user, secret)) end)

  @doc """
  Runs a client call. A call to a client that died or did not answer exits; that
  becomes an error. The exit reason holds the arguments, so also the password: only
  its first part is kept.
  """
  @spec call((-> result)) :: result | {:error, atom} when result: term
  def call(fun) do
    fun.()
  catch
    :exit, {reason, _call} when is_atom(reason) -> {:error, reason}
    :exit, _reason -> {:error, :client_exit}
  end

  @doc "Ends a client. Killed, not stopped: one stuck in a write would not answer."
  @spec drop(pid | nil) :: :ok
  def drop(nil), do: :ok

  def drop(client) do
    Process.unlink(client)
    Process.exit(client, :kill)
    :ok
  end

  @doc "The kind of an error, for logs: server and OAuth texts can name the mail address."
  @spec describe(term) :: atom | String.t()
  def describe({kind, _details}) when is_atom(kind), do: kind
  def describe(%Error{type: type, code: code}) when is_atom(code), do: "#{type} #{code}"
  def describe(%Error{type: type}), do: type
  def describe(reason) when is_atom(reason), do: reason
  def describe(_reason), do: :other
end
