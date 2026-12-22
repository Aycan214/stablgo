/* PostgreSQL's headers name these types; the parser never uses a network. */
#ifndef STABLGO_NETDB_H
#define STABLGO_NETDB_H
#include <sys/socket.h>
#define NI_MAXHOST 1025
#define NI_MAXSERV 32
struct addrinfo { int ai_flags, ai_family, ai_socktype, ai_protocol; socklen_t ai_addrlen; struct sockaddr *ai_addr; char *ai_canonname; struct addrinfo *ai_next; };
#endif
